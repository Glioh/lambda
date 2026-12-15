package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Glioh/lambda/apps/api/internal/agent/internal/agentdb"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/telemetry"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

const (
	maxRunDuration      = time.Minute
	maxEventPayload     = 128 << 10
	maxToolResultBytes  = 32 << 10
	maxToolExecutions   = 4
	cleanupTimeout      = 3 * time.Second
	mockToolName        = "mock.v1.read"
	mockToolDescription = "Read one fixed, run-scoped mock resource."
)

type progressKey struct{}

// ExecuteObserved delivers bounded retained snapshots through the owning request.
// A failed observer cancels execution; it never detaches a background run.
func (s *Service) ExecuteObserved(ctx context.Context, u user.User, runID uuid.UUID, key string, request []byte,
	model ai.InvocationModel, observe func(RunSummary) bool,
) (Run, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	notify := func() {
		summary, err := s.Summary(ctx, u, runID)
		if err != nil || !observe(summary) {
			cancel()
		}
	}
	ctx = context.WithValue(ctx, progressKey{}, notify)

	return s.Execute(ctx, u, runID, key, request, model)
}

func notifyProgress(ctx context.Context) {
	if notify, ok := ctx.Value(progressKey{}).(func()); ok {
		notify()
	}
}

type runScope struct {
	userID, workspaceID, chatID, runID, generationID uuid.UUID
	configVersion                                    string
}

// Execute runs one bounded request-owned loop. The persisted execution claim controls admission;
// Model I/O happens outside transactions, and results commit before tool dispatch.
//
//nolint:gocognit // Keep the persisted run transitions in their execution order.
func (s *Service) Execute(
	ctx context.Context,
	u user.User,
	runID uuid.UUID,
	requestKey string,
	request []byte,
	model ai.InvocationModel,
) (finalRun Run, finalErr error) {
	started := time.Now()

	if u.ID == uuid.Nil || runID == uuid.Nil || model == nil || !validKey(requestKey) || len(request) > maxResultBytes {
		return Run{}, ErrInvalidRequest
	}

	readCtx := ctx

	var replayCancel context.CancelFunc
	if ctx.Err() != nil {
		readCtx, replayCancel = context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer replayCancel()
	}

	deadline := time.Now().Add(maxRunDuration)

	runCtx, cancel := context.WithDeadline(readCtx, deadline)
	defer cancel()

	run, err := s.Get(runCtx, u, runID)
	if err != nil {
		if runCtx.Err() != nil {
			return Run{}, runCtx.Err()
		}

		return Run{}, err
	}

	if run.ConfigVersion == "github-mcp-v1" {
		runCtx = context.WithValue(runCtx, connectorBudgetKey{}, &connectorBudget{})
	}

	start, err := s.q.GetAgentStart(runCtx, agentdb.GetAgentStartParams{UserID: u.ID, RequestKey: requestKey})
	if err != nil {
		if runCtx.Err() != nil {
			return Run{}, runCtx.Err()
		}

		if errors.Is(err, pgx.ErrNoRows) {
			return Run{}, ErrInvalidRequest
		}

		return Run{}, err
	}

	fingerprint := startFingerprint(run.ChatID, run.ConfigVersion, request)
	if !start.RunID.Valid || start.RunID.UUID != runID ||
		!bytes.Equal(start.Fingerprint, fingerprint[:]) {
		return Run{}, ErrInvalidRequest
	}

	if run.Status != "running" {
		return run, nil
	}

	if ctx.Err() != nil {
		return run, nil
	}

	task, err := decodeTask(request)
	if err != nil || !utf8Text(task) || task == "" || len(task) > maxContentBytes {
		return s.finish(runCtx, u, runID, "failed", "invalid_task")
	}

	if !s.enabledConfig(run.ConfigVersion) {
		return s.finish(runCtx, u, runID, "failed", "invalid_config")
	}

	claimed, err := s.claimExecution(runCtx, u.ID, run)
	if err != nil {
		if runCtx.Err() != nil {
			readCtx, readCancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
			defer readCancel()

			return s.Get(readCtx, u, runID)
		}

		return Run{}, err
	}

	if !claimed {
		return s.Get(ctx, u, runID)
	}

	active, registered := s.registerExecution(runID, cancel)
	if !registered {
		return s.Get(ctx, u, runID)
	}
	defer s.unregisterExecution(runID, active)
	defer func() { s.recordOutcome(ctx, finalRun, finalErr, started) }()

	scope := runScope{
		userID: run.UserID, workspaceID: run.ProjectWorkspaceID, chatID: run.ChatID, runID: run.ID,
		generationID: run.GenerationID, configVersion: run.ConfigVersion,
	}
	messages := []ai.InvocationMessage{{Role: ai.RoleUser, Content: task}}
	inputContext := &runContext{scope: scope, route: modelRoute(model)}
	seenTools := map[string]bool{}
	eventBytes := 0

	limits := limitsFor(run.ConfigVersion)
	for step := int16(1); step <= limits.attempts; step++ {
		if runCtx.Err() != nil {
			return s.finishInterrupted(ctx, u, runID, runCtx.Err())
		}

		if err := s.checkExecutable(runCtx, u.ID, scope); err != nil {
			if runCtx.Err() != nil {
				return s.finishInterrupted(ctx, u, runID, runCtx.Err())
			}

			if errors.Is(err, ErrSuperseded) || errors.Is(err, ErrRunTerminal) {
				return s.Get(ctx, u, runID)
			}

			return Run{}, err
		}

		attempts, toolCalls, err := s.runCounts(runCtx, runID)
		if err != nil {
			if runCtx.Err() != nil {
				return s.finishInterrupted(ctx, u, runID, runCtx.Err())
			}

			return Run{}, err
		}

		if attempts >= int32(limits.attempts) {
			return s.finish(runCtx, u, runID, "budget_exhausted", "model_invocations")
		}

		tools, err := s.DiscoverTools(runCtx, u, runID, "", maxDiscoveryPage)
		if err != nil {
			return Run{}, err
		}

		catalog := tools.Tools[:0]
		for _, tool := range tools.Tools {
			if tool.Name == contextReadTool && len(inputContext.references) == 0 {
				continue
			}

			catalog = append(catalog, tool)
		}

		definitions, singleCall := invocationToolDefinitions(catalog)

		request := ai.InvocationRequest{
			InvocationID:             uuid.NewString(),
			AttemptID:                uuid.NewString(),
			Messages:                 messages,
			Tools:                    definitions,
			DisableParallelToolCalls: singleCall,
			MaxTokens:                maxOutputTokens,
			Deadline:                 deadline,
		}

		request, err = s.prepareContext(runCtx, inputContext, request, limits.inputBytes)
		if errors.Is(err, errContextBudget) {
			return s.finish(runCtx, u, runID, "budget_exhausted", "input_tokens")
		}

		if err != nil {
			return s.finish(runCtx, u, runID, "failed", "context_unavailable")
		}

		if modelRoute(model) != inputContext.route {
			return s.finish(runCtx, u, runID, "incomplete", "unsupported_continuation")
		}

		result, payloadBytes, terminal, err := s.runStep(
			runCtx,
			u,
			runID,
			step,
			request,
			model,
			int(toolCalls),
			eventBytes,
			limits,
			inputContext,
		)
		if err != nil {
			return Run{}, err
		}

		if terminal != nil {
			return *terminal, nil
		}

		eventBytes += payloadBytes

		notifyProgress(runCtx)

		if result.Stop == ai.StopFinal {
			final, err := s.Finalize(runCtx, u, runID, "succeeded", contentText(result.Content))
			if err != nil && runCtx.Err() != nil {
				return s.finishInterrupted(ctx, u, runID, runCtx.Err())
			}

			return final, err
		}

		messages = append(
			messages,
			ai.InvocationMessage{
				Role:      ai.RoleAssistant,
				Content:   contentText(result.Content),
				ToolCalls: cloneCalls(result.ToolCalls),
			},
		)

		toolMessages, terminal, addedBytes, err := s.dispatchCalls(
			runCtx,
			ctx,
			u,
			runID,
			scope,
			result.ToolCalls,
			request,
			seenTools,
			eventBytes,
		)
		if err != nil {
			return Run{}, err
		}

		if terminal != nil {
			return *terminal, nil
		}

		eventBytes += addedBytes

		notifyProgress(runCtx)

		messages = append(messages, toolMessages...)
	}

	return s.finish(runCtx, u, runID, "budget_exhausted", "model_invocations")
}

func (s *Service) registerExecution(runID uuid.UUID, cancel context.CancelFunc) (*activeExecution, bool) {
	s.activeMu.Lock()
	if s.activeRuns[runID] != nil {
		s.activeMu.Unlock()
		return nil, false
	}

	active := &activeExecution{cancel: cancel, started: time.Now()}
	s.activeRuns[runID] = active
	s.activeMu.Unlock()

	return active, true
}

func (s *Service) unregisterExecution(runID uuid.UUID, active *activeExecution) {
	s.activeMu.Lock()
	if s.activeRuns[runID] == active {
		delete(s.activeRuns, runID)
	}
	s.activeMu.Unlock()
}

func (s *Service) cancelExecution(runID uuid.UUID) {
	s.activeMu.Lock()
	active := s.activeRuns[runID]
	s.activeMu.Unlock()

	if active != nil {
		active.cancel()
	}
}

func (s *Service) runCounts(ctx context.Context, runID uuid.UUID) (int32, int32, error) {
	attempts, err := s.q.CountAgentAttempts(ctx, runID)
	if err != nil {
		return 0, 0, err
	}

	toolCalls, err := s.q.CountAgentToolCalls(ctx, runID)

	return attempts, toolCalls, err
}

//nolint:gocognit // A step's result must be recorded before any stop or dispatch decision.
func (s *Service) runStep(
	ctx context.Context,
	u user.User,
	runID uuid.UUID,
	step int16,
	request ai.InvocationRequest,
	model ai.InvocationModel,
	priorCalls, eventBytes int,
	limits invocationLimits,
	inputContext *runContext,
) (ai.InvocationResult, int, *Run, error) {
	invoked := time.Now()
	result, invokeErr := model.Invoke(ctx, request)
	telemetry.Invocation(time.Since(invoked), invokeErr != nil || result.Err != nil, len(result.ToolCalls),
		result.Usage.Input, result.Usage.Output, result.Usage.InputKnown, result.Usage.OutputKnown)

	if result.Usage.Certainty == "" {
		result.Usage.Certainty = ai.UsageUnknown
	}

	payloadBytes := invocationBytes(result)
	if result.Usage.Input > limits.inputTokens || result.Usage.Output > maxOutputTokens ||
		payloadBytes > maxResultBytes || outputTokens(result) > limits.outputBytes || eventBytes+payloadBytes > maxEventPayload {
		run, err := s.finish(ctx, u, runID, "budget_exhausted", "output")
		return ai.InvocationResult{}, 0, &run, err
	}

	if priorCalls+len(result.ToolCalls) > maxToolCalls {
		run, err := s.finish(ctx, u, runID, "budget_exhausted", "tool_calls")
		return ai.InvocationResult{}, 0, &run, err
	}

	if invokeErr == nil && result.Err == nil &&
		inputContext.accept(inputContext.scope, model, result.Continuation) != nil {
		result.Err = errContinuation
		result.Stop = ai.StopIncomplete
		result.ToolCalls = nil
	}

	invocationID, attemptID, err := parseIDs(request)
	if err != nil {
		return ai.InvocationResult{}, 0, nil, err
	}

	recordCtx := ctx

	var recordCancel context.CancelFunc
	if ctx.Err() != nil {
		recordCtx, recordCancel = context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	}

	_, recordErr := s.RecordAttempt(recordCtx, u, runID, invocationID, attemptID, step, request, result, invokeErr)

	if recordCancel != nil {
		recordCancel()
	}

	// A durable step retries an unavailable database instead of failing the run; the attempt
	// stays started and becomes unknown if the result was never recorded.
	if transientDurable(ctx, recordErr) {
		return ai.InvocationResult{}, 0, nil, recordErr
	}

	if recordErr != nil {
		if errors.Is(recordErr, ErrCommitUnconfirmed) {
			return ai.InvocationResult{}, 0, nil, recordErr
		}

		if ctx.Err() != nil {
			run, err := s.finishInterrupted(ctx, u, runID, ctx.Err())
			return ai.InvocationResult{}, 0, &run, err
		}

		if errors.Is(recordErr, ErrSuperseded) || errors.Is(recordErr, ErrRunTerminal) {
			run, err := s.Get(ctx, u, runID)
			return ai.InvocationResult{}, 0, &run, err
		}

		status := "failed"
		if errors.Is(result.Err, ai.ErrIncomplete) || result.Stop == ai.StopIncomplete {
			status = "incomplete"
		}

		run, err := s.finish(ctx, u, runID, status, "invalid_invocation")

		return ai.InvocationResult{}, 0, &run, err
	}

	if errors.Is(result.Err, errContinuation) {
		run, err := s.finish(ctx, u, runID, "incomplete", "unsupported_continuation")
		return ai.InvocationResult{}, 0, &run, err
	}

	if invokeErr != nil || result.Err != nil || result.Cancelled || result.Stop == ai.StopCancelled ||
		ctx.Err() != nil {
		cause := invokeErr
		if cause == nil {
			cause = result.Err
		}

		if cause == nil && (result.Cancelled || result.Stop == ai.StopCancelled) {
			cause = context.Canceled
		}

		if cause == nil {
			cause = ctx.Err()
		}

		run, err := s.finishInterrupted(ctx, u, runID, cause)

		return ai.InvocationResult{}, 0, &run, err
	}

	status, reason := "", ""

	switch result.Stop {
	case ai.StopFailed:
		status, reason = "failed", "provider_error"
	case ai.StopIncomplete, ai.StopUnknown, ai.StopPaused:
		status, reason = "incomplete", "incomplete_invocation"
	case ai.StopRefusal:
		status, reason = "failed", "refusal"
	case ai.StopLength:
		status, reason = "incomplete", "length"
	default:
		if err := ai.ValidateInvocation(request, result); err != nil {
			status, reason = "incomplete", "invalid_invocation"
		}
	}

	if status != "" {
		run, err := s.finish(ctx, u, runID, status, reason)
		return ai.InvocationResult{}, 0, &run, err
	}

	if result.Stop == ai.StopFinal && contentText(result.Content) == "" {
		run, err := s.finish(ctx, u, runID, "incomplete", "empty_final")
		return ai.InvocationResult{}, 0, &run, err
	}

	return result, payloadBytes, nil, nil
}

//nolint:gocognit // Each call must preserve the run's ordered authorization and terminal transitions.
func (s *Service) dispatchCalls(
	runCtx, requestCtx context.Context,
	u user.User,
	runID uuid.UUID,
	scope runScope,
	calls []ai.ToolCall,
	request ai.InvocationRequest,
	seen map[string]bool,
	eventBytes int,
) ([]ai.InvocationMessage, *Run, int, error) {
	messages := make([]ai.InvocationMessage, 0, len(calls))
	addedBytes := 0

	for _, call := range calls {
		if runCtx.Err() != nil {
			run, err := s.finishInterrupted(requestCtx, u, runID, runCtx.Err())
			return nil, &run, 0, err
		}

		if u.ID != scope.userID {
			return nil, nil, 0, ErrRunNotFound
		}

		if err := s.checkExecutable(runCtx, u.ID, scope); err != nil {
			if runCtx.Err() != nil {
				run, err := s.finishInterrupted(requestCtx, u, runID, runCtx.Err())
				return nil, &run, 0, err
			}

			if errors.Is(err, ErrSuperseded) || errors.Is(err, ErrRunTerminal) {
				run, err := s.Get(requestCtx, u, runID)
				return nil, &run, 0, err
			}

			return nil, nil, 0, err
		}

		invocationID, attemptID, err := parseIDs(request)
		if err != nil {
			return nil, nil, 0, err
		}

		fingerprint := call.Name + "\x00" + string(call.Arguments)
		if seen[fingerprint] {
			run, err := s.finish(runCtx, u, runID, "incomplete", "no_progress")
			return nil, &run, 0, err
		}

		seen[fingerprint] = true

		dispatched, err := s.DispatchTool(runCtx, u, runID, invocationID, attemptID, call)
		//nolint:nestif // Preserve distinct cancellation, uncertain, superseded and definite failure outcomes.
		if err != nil {
			if runCtx.Err() != nil {
				run, finishErr := s.finishInterrupted(requestCtx, u, runID, runCtx.Err())
				return nil, &run, 0, finishErr
			}

			if errors.Is(err, ErrCommitUnconfirmed) || errors.Is(err, ErrToolInProgress) {
				return nil, nil, 0, fmt.Errorf("tool_execution_unconfirmed: %w", err)
			}

			if errors.Is(err, ErrSuperseded) || errors.Is(err, ErrRunTerminal) {
				run, getErr := s.Get(requestCtx, u, runID)
				return nil, &run, 0, getErr
			}

			if transientDurable(runCtx, err) {
				return nil, nil, 0, err
			}

			reason := "tool_error"

			if codeErr, ok := errors.AsType[*codeFailure](err); ok {
				reason = "code_" + codeErr.Stage + "_" + codeErr.Class
			}

			if errors.Is(err, context.DeadlineExceeded) {
				reason = "tool_timeout"
			}

			if errors.Is(err, ErrToolBudgetExceeded) {
				reason = "tool_admission_budget"
			}

			run, finishErr := s.finish(runCtx, u, runID, "failed", reason)

			return nil, &run, 0, finishErr
		}

		value := dispatched.Value

		if len(value) > maxToolResultBytes || eventBytes+addedBytes+len(value) > maxEventPayload {
			run, finishErr := s.finish(runCtx, u, runID, "budget_exhausted", "tool_output")
			return nil, &run, 0, finishErr
		}

		addedBytes += len(value)

		messages = append(
			messages,
			ai.InvocationMessage{
				Role:       ai.RoleTool,
				ToolResult: &ai.ToolResult{CallID: call.ID, Value: append(json.RawMessage(nil), value...)},
			},
		)
	}

	return messages, nil, addedBytes, nil
}

func decodeTask(request []byte) (string, error) {
	decoder := json.NewDecoder(bytes.NewReader(request))

	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return "", ErrInvalidRequest
	}

	var (
		task     string
		scenario string
	)

	seenTask := false
	seenScenario := false

	for decoder.More() {
		field, err := decoder.Token()
		if err != nil {
			return "", ErrInvalidRequest
		}

		switch field {
		case "task":
			if seenTask || decoder.Decode(&task) != nil {
				return "", ErrInvalidRequest
			}

			seenTask = true
		case "scenario":
			if seenScenario || decoder.Decode(&scenario) != nil ||
				(scenario != "zero" && scenario != "one" && scenario != "batch") {
				return "", ErrInvalidRequest
			}

			seenScenario = true
		default:
			return "", ErrInvalidRequest
		}
	}

	if _, err := decoder.Token(); err != nil || !seenTask {
		return "", ErrInvalidRequest
	}

	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return "", ErrInvalidRequest
	}

	return task, nil
}

func (s *Service) checkExecutable(ctx context.Context, userID uuid.UUID, scope runScope) error {
	if !s.Available() {
		return ErrInvalidRequest
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}

	defer func() { _ = tx.Rollback(ctx) }()

	current, err := s.chats.LockAgentPublicationTx(ctx, tx, userID, scope.chatID)
	if err != nil {
		return err
	}

	run, err := s.q.WithTx(tx).
		GetAgentRunForUpdate(ctx, agentdb.GetAgentRunForUpdateParams{ID: scope.runID, UserID: userID})
	if err != nil {
		return runLookupError(err)
	}

	if run.Status != "running" {
		return ErrRunTerminal
	}

	if current != scope.generationID || run.UserID != scope.userID || run.ProjectWorkspaceID != scope.workspaceID ||
		run.ChatID != scope.chatID ||
		run.ConfigVersion != scope.configVersion {
		terminalResult, _ := json.Marshal(struct {
			Outcome string `json:"outcome"`
		}{"superseded"})
		if _, err := s.q.WithTx(tx).FinishAgentRun(ctx, agentdb.FinishAgentRunParams{
			ID:             scope.runID,
			Status:         "superseded",
			TerminalResult: terminalResult,
			PublicationID: uuid.NullUUID{
				UUID:  uuid.NewSHA1(run.ID, []byte("agent-publication:"+run.GenerationID.String())),
				Valid: true,
			},
		}); err != nil {
			return err
		}

		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("%w: %w", ErrCommitUnconfirmed, err)
		}

		return ErrSuperseded
	}

	return tx.Commit(ctx)
}

// claimExecution is the durable admission point; no model call may precede its commit.
func (s *Service) claimExecution(ctx context.Context, userID uuid.UUID, expected Run) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	current, err := s.chats.LockAgentPublicationTx(ctx, tx, userID, expected.ChatID)
	if err != nil {
		return false, err
	}

	q := s.q.WithTx(tx)

	run, err := q.GetAgentRunForUpdate(ctx, agentdb.GetAgentRunForUpdateParams{ID: expected.ID, UserID: userID})
	if err != nil {
		return false, runLookupError(err)
	}

	if run.Status != "running" {
		if err := tx.Commit(ctx); err != nil {
			return false, err
		}

		return false, nil
	}

	if run.GenerationID != expected.GenerationID || !s.enabledConfig(run.ConfigVersion) ||
		current != run.GenerationID {
		if current != run.GenerationID {
			terminalResult, _ := json.Marshal(struct {
				Outcome string `json:"outcome"`
			}{"superseded"})
			if _, err := q.FinishAgentRun(ctx, agentdb.FinishAgentRunParams{
				ID: run.ID, Status: "superseded", TerminalResult: terminalResult,
				PublicationID: uuid.NullUUID{UUID: publicationID(run), Valid: true},
			}); err != nil {
				return false, err
			}
		}

		if err := tx.Commit(ctx); err != nil {
			return false, err
		}

		return false, nil
	}

	n, err := q.ClaimAgentExecution(ctx, agentdb.ClaimAgentExecutionParams{ID: run.ID, UserID: userID})
	if err != nil {
		return false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("claim agent execution commit: %w", err)
	}

	return n == 1, nil
}

//nolint:wsl_v5 // Keep the backend's input guards adjacent.
func dispatchMock(ctx context.Context, scope runScope, call ai.ToolCall) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if scope.userID == uuid.Nil || scope.chatID == uuid.Nil || scope.runID == uuid.Nil ||
		scope.configVersion != "mock-v1" ||
		call.Name != mockToolName ||
		len(call.Arguments) == 0 ||
		len(call.Arguments) > maxToolArgsBytes {
		return nil, ErrInvalidRequest
	}

	key, err := parseMockKey(call.Arguments)
	if err != nil {
		return nil, err
	}

	switch key {
	case "alpha":
		return mockResource(scope, "mock alpha")
	case "beta":
		return mockResource(scope, "mock beta")
	default:
		return nil, ErrInvalidRequest
	}
}

// dispatchTrusted admits only a tool call in the exact result committed by RecordAttempt.
// MCP adapters added later must enter here with the same persisted invocation identity.
//
//nolint:gocognit // The ordered checks are the authorization and result-release boundary.
func (s *Service) dispatchTrusted(
	ctx context.Context,
	scope runScope,
	invocationID, attemptID uuid.UUID,
	call ai.ToolCall,
) (json.RawMessage, string, string, error) {
	if scope.userID == uuid.Nil || scope.workspaceID == uuid.Nil || scope.chatID == uuid.Nil ||
		scope.runID == uuid.Nil || scope.generationID == uuid.Nil || invocationID == uuid.Nil ||
		attemptID == uuid.Nil {
		return nil, "", "", ErrInvalidRequest
	}

	attempt, err := s.q.GetAgentAttempt(ctx, agentdb.GetAgentAttemptParams{RunID: scope.runID, ID: attemptID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, "", "", ErrInvalidRequest
		}

		return nil, "", "", err
	}

	if attempt.GenerationID != scope.generationID || attempt.Outcome != "completed" {
		return nil, "", "", ErrInvalidRequest
	}

	step, err := s.q.GetAgentStep(ctx, agentdb.GetAgentStepParams{
		RunID: scope.runID, InvocationID: invocationID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, "", "", ErrInvalidRequest
		}

		return nil, "", "", err
	}

	if step.ID != attempt.StepID {
		return nil, "", "", ErrIdentityMismatch
	}

	var persisted storedInvocation
	if json.Unmarshal(attempt.Result, &persisted) != nil || persisted.InvocationID != invocationID.String() ||
		persisted.AttemptID != attemptID.String() || persisted.Stop != ai.StopToolCalls {
		return nil, "", "", ErrInvalidRequest
	}

	argumentDigest, err := canonicalToolArgumentDigest(call)
	if err != nil {
		return nil, "", "", err
	}

	recorded := false

	for _, storedCall := range persisted.ToolCalls {
		storedDigest, digestErr := canonicalToolArgumentDigest(storedCall)
		if digestErr == nil && storedCall.ID == call.ID && storedCall.Name == call.Name &&
			storedDigest == argumentDigest {
			recorded = true
			break
		}
	}

	if !recorded {
		nested, nestedErr := s.q.GetAgentNestedCall(ctx, agentdb.GetAgentNestedCallParams{
			RunID: scope.runID, InvocationID: invocationID, ProviderCallID: call.ID,
		})
		if nestedErr != nil && !errors.Is(nestedErr, pgx.ErrNoRows) {
			return nil, "", "", nestedErr
		}

		digestBytes, _ := hex.DecodeString(argumentDigest)
		if nestedErr != nil || nested.AttemptID != attemptID || nested.ToolName != call.Name ||
			!bytes.Equal(nested.ArgumentDigest, digestBytes) {
			return nil, "", "", ErrIdentityMismatch
		}
	}

	tool, ok := s.toolDescriptor(call.Name, scope.configVersion)
	if !ok || !authorizedToolDescriptor(tool, len(call.Arguments)) {
		return nil, "", "", ErrInvalidRequest
	}

	executionBytes, _ := json.Marshal(struct {
		RunID       uuid.UUID `json:"run_id"`
		Invocation  uuid.UUID `json:"invocation_id"`
		ProviderID  string    `json:"provider_call_id"`
		Tool        string    `json:"tool"`
		ToolVersion string    `json:"tool_version"`
	}{scope.runID, invocationID, call.ID, call.Name, tool.Version})
	executionHash := sha256.Sum256(executionBytes)
	executionID := uuid.UUID(executionHash[:16])
	digestBytes, _ := hex.DecodeString(argumentDigest)

	reservation, replay, err := s.reserveToolExecution(
		ctx,
		scope,
		invocationID,
		attemptID,
		call,
		tool,
		executionID,
		digestBytes,
	)
	if err != nil {
		return nil, "", "", err
	}

	if replay {
		// shortcut: JSONB can expand exponent notation past the cap; version storage if byte-stable numeric replay is required.
		var compact bytes.Buffer
		if json.Compact(&compact, reservation) != nil {
			return nil, "", "", ErrInvalidRequest
		}

		reservation = compact.Bytes()

		if validateToolOutput(tool, scope, reservation, call.Arguments) != nil {
			return nil, "", "", ErrInvalidRequest
		}

		return append(json.RawMessage(nil), reservation...), executionID.String(), argumentDigest, nil
	}

	timeout := time.Duration(tool.TimeoutMillis) * time.Millisecond

	var finishConnectorBudget func()
	if tool.Backend == "mcp_stdio" {
		timeout, finishConnectorBudget = beginConnectorBudget(ctx, timeout)
		defer finishConnectorBudget()

		if timeout <= 0 {
			return nil, "", "", context.DeadlineExceeded
		}
	}

	toolCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var encoded json.RawMessage

	switch tool.Backend {
	case "native_public_fixture":
		encoded, err = dispatchPublicRead(toolCtx, call.Arguments)
	case "native_context":
		encoded, err = s.readContextResult(toolCtx, scope, call.Arguments)
	case "native_fixture":
		encoded, err = dispatchRecords(toolCtx, scope, call.Arguments)
	case "e2b_code":
		encoded, err = s.executeCode(toolCtx, scope, invocationID, attemptID, call)
	case "native_mock":
		encoded, err = s.mockBackend(toolCtx, scope, call)
	case "native_write":
		encoded, err = s.approvedWrite(toolCtx, scope, invocationID, call, executionID)
	case "mcp_stdio":
		if s.connector == nil {
			return nil, "", "", ErrInvalidRequest
		}

		encoded, err = s.connector.Call(toolCtx, scope, tool.Name, call.Arguments)
	default:
		return nil, "", "", ErrInvalidRequest
	}

	if err != nil {
		return nil, "", "", backendFailure(toolCtx, err)
	}

	if err := toolCtx.Err(); err != nil {
		return nil, "", "", err
	}

	if len(encoded) > tool.MaxOutputBytes {
		return nil, "", "", ErrInvalidRequest
	}

	if validateToolOutput(tool, scope, encoded, call.Arguments) != nil {
		return nil, "", "", ErrInvalidRequest
	}

	if err := toolCtx.Err(); err != nil {
		return nil, "", "", err
	}

	if err := s.completeToolExecution(toolCtx, scope, invocationID, call, tool, digestBytes, encoded); err != nil {
		return nil, "", "", err
	}

	if err := toolCtx.Err(); err != nil {
		return nil, "", "", err
	}

	return append(json.RawMessage(nil), encoded...), executionID.String(), argumentDigest, nil
}

// backendFailure keeps backend error text away from every caller (Execute, bridges, activities):
// a deadline or cancellation is reported as such, boundary sentinels pass through unchanged and
// anything else becomes ErrToolBackend.
func backendFailure(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}

	if detail, ok := errors.AsType[*codeFailure](err); ok {
		return &codeFailure{
			Stage:    detail.Stage,
			Class:    detail.Class,
			ExitCode: detail.ExitCode,
			Err:      backendFailure(ctx, detail.Err),
		}
	}

	for _, known := range []error{
		context.DeadlineExceeded, context.Canceled, ErrInvalidRequest, ErrIdentityMismatch, ErrSuperseded,
		ErrRunTerminal, ErrCommitUnconfirmed, ErrToolInProgress, ErrToolBudgetExceeded,
	} {
		if errors.Is(err, known) {
			return known
		}
	}

	return ErrToolBackend
}

// reserveToolExecution commits admission before backend work. A committed reservation without
// a result is intentionally never reclaimed: the backend's outcome may be unknown.
//
//nolint:wsl_v5,gocognit // Reservation steps stay in the order used to establish atomic admission.
func (s *Service) reserveToolExecution(
	ctx context.Context, scope runScope, invocationID, attemptID uuid.UUID,
	call ai.ToolCall, tool toolDescriptor, executionID uuid.UUID, digest []byte,
) (json.RawMessage, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	current, err := s.chats.LockAgentPublicationTx(ctx, tx, scope.userID, scope.chatID)
	if err != nil {
		return nil, false, err
	}
	q := s.q.WithTx(tx)
	run, err := q.GetAgentRunForUpdate(ctx, agentdb.GetAgentRunForUpdateParams{ID: scope.runID, UserID: scope.userID})
	if err != nil {
		return nil, false, runLookupError(err)
	}
	if err := executableRun(run, current, scope); err != nil {
		return nil, false, err
	}
	id := toolExecutionKey(scope, invocationID, call, tool)
	inserted, err := q.CreateAgentToolExecution(ctx, agentdb.CreateAgentToolExecutionParams{
		RunID: id.runID, InvocationID: id.invocationID, AttemptID: attemptID,
		ProviderCallID: id.providerCallID, ToolName: id.toolName, ToolVersion: id.toolVersion,
		ExecutionID: executionID, ArgumentDigest: digest,
	})
	if err != nil {
		return nil, false, err
	}
	if inserted == 0 {
		record, err := q.GetAgentToolExecution(ctx, id.params())
		if err != nil {
			return nil, false, err
		}
		if record.AttemptID != attemptID || record.ExecutionID != executionID ||
			!bytes.Equal(record.ArgumentDigest, digest) {
			return nil, false, ErrIdentityMismatch
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, false, fmt.Errorf("read tool execution commit: %w", err)
		}
		if record.State == "completed" {
			return record.Result, true, nil
		}
		return nil, false, ErrToolInProgress
	}
	count, err := q.CountAgentToolExecutions(ctx, scope.runID)
	if err != nil {
		return nil, false, err
	}
	if count > maxToolExecutions {
		return nil, false, ErrToolBudgetExceeded
	}
	if call.Name == "codemode" {
		count, err := q.CountAgentCodeExecutions(ctx, scope.runID)
		if err != nil {
			return nil, false, err
		}
		if count > 1 {
			return nil, false, ErrToolBudgetExceeded
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, fmt.Errorf("tool admission commit: %w: %w", ErrCommitUnconfirmed, err)
	}
	return nil, false, nil
}

//nolint:wsl_v5 // Result commit follows the same authorization lock order as admission.
func (s *Service) completeToolExecution(
	ctx context.Context, scope runScope, invocationID uuid.UUID, call ai.ToolCall,
	tool toolDescriptor, digest, result []byte,
) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	current, err := s.chats.LockAgentPublicationTx(ctx, tx, scope.userID, scope.chatID)
	if err != nil {
		return err
	}
	q := s.q.WithTx(tx)
	run, err := q.GetAgentRunForUpdate(ctx, agentdb.GetAgentRunForUpdateParams{ID: scope.runID, UserID: scope.userID})
	if err != nil {
		return runLookupError(err)
	}
	if err := executableRun(run, current, scope); err != nil {
		return err
	}
	id := toolExecutionKey(scope, invocationID, call, tool)
	resultJSON, err := json.Marshal(json.RawMessage(result))
	if err != nil || len(resultJSON) > maxToolResultBytes {
		return ErrInvalidRequest
	}
	n, err := q.CompleteAgentToolExecution(ctx, agentdb.CompleteAgentToolExecutionParams{
		RunID: id.runID, InvocationID: id.invocationID, ProviderCallID: id.providerCallID,
		ToolName: id.toolName, ToolVersion: id.toolVersion, ArgumentDigest: digest, Result: resultJSON,
	})
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrCommitUnconfirmed
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("tool result commit: %w: %w", ErrCommitUnconfirmed, err)
	}
	return nil
}

type toolExecutionIdentity struct {
	runID, invocationID                   uuid.UUID
	providerCallID, toolName, toolVersion string
}

func toolExecutionKey(
	scope runScope,
	invocationID uuid.UUID,
	call ai.ToolCall,
	tool toolDescriptor,
) toolExecutionIdentity {
	return toolExecutionIdentity{scope.runID, invocationID, call.ID, call.Name, tool.Version}
}

func (id toolExecutionIdentity) params() agentdb.GetAgentToolExecutionParams {
	return agentdb.GetAgentToolExecutionParams{
		RunID:          id.runID,
		InvocationID:   id.invocationID,
		ProviderCallID: id.providerCallID,
		ToolName:       id.toolName,
		ToolVersion:    id.toolVersion,
	}
}

//nolint:wsl_v5 // These checks are ordered authorization fences.
func executableRun(run agentdb.AgentRun, current uuid.UUID, scope runScope) error {
	if run.Status != "running" {
		return ErrRunTerminal
	}
	if current != scope.generationID || run.GenerationID != scope.generationID || run.UserID != scope.userID ||
		run.ProjectWorkspaceID != scope.workspaceID || run.ChatID != scope.chatID || run.ConfigVersion != scope.configVersion {
		return ErrSuperseded
	}
	return nil
}

// MockResource is the only output contract currently enabled for dispatch.
type MockResource struct {
	UserID        uuid.UUID `json:"user_id"`
	ChatID        uuid.UUID `json:"chat_id"`
	RunID         uuid.UUID `json:"run_id"`
	ConfigVersion string    `json:"config_version"`
	Value         string    `json:"value"`
}

// ToolResult contains only a validated, run-bound result and redacted correlation data.
type ToolResult struct {
	ExecutionID    string
	ArgumentDigest string
	Value          json.RawMessage
	Resource       MockResource
}

// DispatchTool is the shared trusted boundary for native and future MCP adapters. Identity
// and scope come from the persisted run; callers cannot supply User, Chat or generation IDs.
func (s *Service) DispatchTool(
	ctx context.Context,
	u user.User,
	runID, invocationID, attemptID uuid.UUID,
	call ai.ToolCall,
) (out ToolResult, returnedErr error) {
	started := time.Now()
	defer func() {
		telemetry.Tool(time.Since(started), returnedErr != nil)

		if returnedErr != nil {
			s.metrics.denied.Add(1)
		}
	}()

	run, err := s.Get(ctx, u, runID)
	if err != nil {
		telemetry.Logger(ctx).WarnContext(ctx, "agent tool dispatch",
			"run_id", runID.String(), "tool_version", "1", "outcome", "denied")

		return ToolResult{}, err
	}

	scope := runScope{
		userID: run.UserID, workspaceID: run.ProjectWorkspaceID, chatID: run.ChatID,
		runID: run.ID, generationID: run.GenerationID, configVersion: run.ConfigVersion,
	}
	if err := s.checkExecutable(ctx, u.ID, scope); err != nil {
		telemetry.Logger(ctx).WarnContext(ctx, "agent tool dispatch",
			"run_id", run.ID.String(), "tool_version", "1", "outcome", "denied")

		return ToolResult{}, err
	}

	value, executionID, argumentDigest, err := s.dispatchTrusted(ctx, scope, invocationID, attemptID, call)
	if err != nil {
		telemetry.Logger(ctx).WarnContext(ctx, "agent tool dispatch",
			"run_id", run.ID.String(), "tool_version", "1", "outcome", "denied")

		return ToolResult{}, err
	}

	if err := s.checkExecutable(ctx, u.ID, scope); err != nil {
		return ToolResult{}, err
	}

	telemetry.Logger(ctx).InfoContext(ctx, "agent tool dispatch",
		"execution_id", executionID, "argument_digest", argumentDigest,
		"tool", call.Name, "tool_version", "1", "outcome", "allowed")

	result := ToolResult{ExecutionID: executionID, ArgumentDigest: argumentDigest, Value: value}
	if call.Name == mockToolName {
		result.Resource, _ = validateMockOutput(scope, value)
	}

	return result, nil
}

func mockToolDescriptor(name string) (toolDescriptor, bool) {
	for _, tool := range authorizedCatalog(fixedToolCatalog(), "mock-v1") {
		if tool.Name == name {
			return tool, true
		}
	}

	return toolDescriptor{}, false
}

func (s *Service) toolDescriptor(name, configVersion string) (toolDescriptor, bool) {
	if !s.toolAllowed(name) {
		return toolDescriptor{}, false
	}

	if name == publicReadTool && configVersion == publicEvaluationConfig && s.publicEvaluationTools {
		return publicReadDescriptor(), true
	}

	if name == contextReadTool && s.contextArtifacts != nil && s.enabledConfig(configVersion) {
		return contextReadDescriptor(), true
	}

	if name == "codemode" && s.enabledConfig(configVersion) && s.codeSandbox != nil {
		return codeDescriptor(), true
	}

	if name == recordsToolName && configVersion == evaluationConfig && s.evaluationTools {
		return recordsDescriptor(), true
	}

	if configVersion == "mock-v1" {
		return mockToolDescriptor(name)
	}

	if configVersion == WriteConfig && s.writeBackend != nil {
		if name == writeToolName {
			return writeDescriptor(), true
		}

		return mockToolDescriptor(name)
	}

	if configVersion != "github-mcp-v1" || s.connector == nil {
		return toolDescriptor{}, false
	}

	for _, tool := range authorizedCatalog(fixedToolCatalog(), configVersion) {
		if tool.Name == name {
			return tool, true
		}
	}

	return toolDescriptor{}, false
}

func authorizedMockDescriptor(tool toolDescriptor, inputBytes int) bool {
	return tool.Version == "1" && tool.Backend == "native_mock" && tool.Capability == "mock.read" &&
		tool.Effect == "read" && tool.RetryClass == "safe_read" && tool.TimeoutMillis == 1000 &&
		tool.OutputContract == "Run-scoped mock resource JSON." &&
		tool.SchemaDigest == schemaDigest(json.RawMessage(mockToolSchema)) &&
		tool.MaxInputBytes == maxToolArgsBytes && inputBytes <= tool.MaxInputBytes &&
		tool.MaxOutputBytes == maxToolResultBytes
}

func authorizedToolDescriptor(tool toolDescriptor, inputBytes int) bool {
	if tool.Backend == "native_public_fixture" {
		return validPublicDescriptor(tool, inputBytes)
	}

	if tool.Backend == "native_context" {
		want := contextReadDescriptor()

		return tool.Name == want.Name && tool.Version == want.Version && tool.Capability == want.Capability &&
			tool.Effect == want.Effect &&
			tool.RetryClass == want.RetryClass &&
			tool.TimeoutMillis == want.TimeoutMillis &&
			tool.SchemaDigest == want.SchemaDigest &&
			tool.OutputContract == want.OutputContract &&
			tool.MaxInputBytes == want.MaxInputBytes &&
			tool.MaxOutputBytes == want.MaxOutputBytes &&
			inputBytes <= want.MaxInputBytes
	}

	if tool.Backend == "native_fixture" {
		want := recordsDescriptor()

		return tool.Name == want.Name && tool.Version == want.Version && tool.Capability == want.Capability &&
			tool.Effect == want.Effect &&
			tool.RetryClass == want.RetryClass &&
			tool.TimeoutMillis == want.TimeoutMillis &&
			tool.SchemaDigest == want.SchemaDigest &&
			tool.OutputContract == want.OutputContract &&
			tool.MaxInputBytes == want.MaxInputBytes &&
			tool.MaxOutputBytes == want.MaxOutputBytes &&
			inputBytes <= want.MaxInputBytes
	}

	if tool.Backend == "e2b_code" {
		want := codeDescriptor()

		return tool.Name == want.Name && tool.Version == want.Version && tool.Capability == want.Capability &&
			tool.Effect == want.Effect && tool.RetryClass == want.RetryClass && tool.TimeoutMillis == want.TimeoutMillis &&
			tool.SchemaDigest == want.SchemaDigest && tool.MaxInputBytes == want.MaxInputBytes && tool.MaxOutputBytes == want.MaxOutputBytes &&
			inputBytes <= tool.MaxInputBytes && tool.OutputContract == want.OutputContract
	}

	if tool.Backend == "native_mock" {
		return authorizedMockDescriptor(tool, inputBytes)
	}

	if tool.Backend == "native_write" {
		return authorizedWriteDescriptor(tool, inputBytes)
	}

	return tool.Backend == "mcp_stdio" && tool.Version == "1" && tool.Effect == "read" &&
		tool.RetryClass == "no_retry" && tool.TimeoutMillis == 10_000 &&
		tool.MaxInputBytes == 8<<10 && inputBytes <= tool.MaxInputBytes &&
		tool.MaxOutputBytes == maxToolResultBytes &&
		(tool.Name == "issue_read" && tool.Capability == "github.issue.read" &&
			tool.SchemaDigest == schemaDigest(json.RawMessage(issueSchema)) ||
			tool.Name == "get_file_contents" && tool.Capability == "github.contents.read" &&
				tool.SchemaDigest == schemaDigest(json.RawMessage(fileSchema)))
}

func canonicalToolArgumentDigest(call ai.ToolCall) (string, error) {
	if call.ID == "" || len(call.Arguments) == 0 ||
		len(call.Arguments) > maxToolArgsBytes || !utf8.Valid(call.Arguments) {
		return "", ErrInvalidRequest
	}

	switch call.Name {
	case publicReadTool:
		if _, err := parsePublicRead(call.Arguments); err != nil {
			return "", err
		}
	case contextReadTool:
		if _, err := parseContextRead(call.Arguments); err != nil {
			return "", err
		}
	case recordsToolName:
		if _, err := parseRecordsSeed(call.Arguments); err != nil {
			return "", err
		}
	case "codemode":
		if _, err := parseCode(call.Arguments); err != nil {
			return "", err
		}
	case mockToolName:
		if _, err := parseMockKey(call.Arguments); err != nil {
			return "", err
		}
	case writeToolName:
		if _, err := parseWriteTitle(call.Arguments); err != nil {
			return "", err
		}
	default:
		if err := validateGitHubArguments(call.Name, call.Arguments); err != nil {
			return "", err
		}
	}

	decoder := json.NewDecoder(bytes.NewReader(call.Arguments))
	decoder.UseNumber()

	var parsed any
	if err := decoder.Decode(&parsed); err != nil {
		return "", ErrInvalidRequest
	}

	canonical, err := json.Marshal(parsed)
	if err != nil {
		return "", ErrInvalidRequest
	}

	digest := sha256.Sum256(canonical)

	return hex.EncodeToString(digest[:]), nil
}

func parseMockKey(arguments []byte) (string, error) {
	if len(arguments) == 0 || len(arguments) > maxToolArgsBytes || !utf8.Valid(arguments) {
		return "", ErrInvalidRequest
	}

	decoder := json.NewDecoder(bytes.NewReader(arguments))

	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return "", ErrInvalidRequest
	}

	seen := false

	var key string

	for decoder.More() {
		field, err := decoder.Token()
		if err != nil || field != "key" || seen {
			return "", ErrInvalidRequest
		}

		seen = true

		if decoder.Decode(&key) != nil {
			return "", ErrInvalidRequest
		}
	}

	if _, err := decoder.Token(); err != nil || !seen {
		return "", ErrInvalidRequest
	}

	var extra any
	if !errors.Is(decoder.Decode(&extra), io.EOF) || key != "alpha" && key != "beta" {
		return "", ErrInvalidRequest
	}

	return key, nil
}

func validateMockOutput(scope runScope, value []byte) (MockResource, error) {
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.DisallowUnknownFields()

	var got MockResource
	if decoder.Decode(&got) != nil || got.UserID != scope.userID || got.ChatID != scope.chatID ||
		got.RunID != scope.runID || got.ConfigVersion != scope.configVersion ||
		got.Value != "mock alpha" && got.Value != "mock beta" {
		return MockResource{}, ErrInvalidRequest
	}

	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return MockResource{}, ErrInvalidRequest
	}

	return got, nil
}

//nolint:gocognit // Every backend validates its own bounded, run-bound output contract here.
func validateToolOutput(tool toolDescriptor, scope runScope, value, arguments []byte) error {
	if len(value) == 0 || len(value) > tool.MaxOutputBytes || !json.Valid(value) {
		return ErrInvalidRequest
	}

	if tool.Backend == "native_public_fixture" {
		args, err := parsePublicRead(arguments)
		if err != nil {
			return err
		}

		expected, err := publicReadValue(args)
		if err != nil || !sameJSON(expected, value) {
			return ErrInvalidRequest
		}

		return nil
	}

	if tool.Backend == "native_mock" {
		_, err := validateMockOutput(scope, value)
		return err
	}

	if tool.Backend == "native_context" {
		return validateContextReadOutput(scope, value, arguments)
	}

	if tool.Backend == "native_write" {
		return validateWriteOutput(value)
	}

	if tool.Backend == "native_fixture" {
		seed, err := parseRecordsSeed(arguments)
		if err != nil {
			return err
		}

		expected, err := recordsValue(scope, seed)
		if err != nil || !sameJSON(expected, value) {
			return ErrInvalidRequest
		}

		return nil
	}

	if tool.Backend == "e2b_code" {
		var result struct {
			Value json.RawMessage `json:"value"`
		}
		if strictCodeJSON(value, &result) != nil || len(result.Value) == 0 {
			return ErrInvalidRequest
		}

		return nil
	}

	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.DisallowUnknownFields()

	var result struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if decoder.Decode(&result) != nil || len(result.Content) == 0 {
		return ErrInvalidRequest
	}

	if decoder.Decode(new(any)) != io.EOF {
		return ErrInvalidRequest
	}

	for _, content := range result.Content {
		if content.Type != "text" || !utf8.ValidString(content.Text) || strings.ContainsRune(content.Text, 0) {
			return ErrInvalidRequest
		}
	}

	return nil
}

func mockResource(scope runScope, value string) (json.RawMessage, error) {
	return json.Marshal(struct {
		UserID        uuid.UUID `json:"user_id"`
		ChatID        uuid.UUID `json:"chat_id"`
		RunID         uuid.UUID `json:"run_id"`
		ConfigVersion string    `json:"config_version"`
		Value         string    `json:"value"`
	}{scope.userID, scope.chatID, scope.runID, scope.configVersion, value})
}

func (s *Service) finish(ctx context.Context, u user.User, runID uuid.UUID, status, reason string) (Run, error) {
	if ctx.Err() != nil {
		return s.finishInterrupted(ctx, u, runID, ctx.Err())
	}

	return s.finalize(ctx, u, runID, status, "", reason)
}

func (s *Service) finishInterrupted(ctx context.Context, u user.User, runID uuid.UUID, cause error) (Run, error) {
	// A durable executor that lost its worker leaves the run to the next attempt; only the
	// request-owned path and explicit cancellation record an interrupted terminal outcome.
	if errors.Is(context.Cause(ctx), ErrExecutorLost) {
		return Run{}, ErrExecutorLost
	}

	status, reason := "failed", "provider_error"
	if errors.Is(cause, context.Canceled) {
		status, reason = "cancelled", "cancelled"
	} else if errors.Is(cause, context.DeadlineExceeded) {
		reason = "deadline"
	}

	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	return s.finalize(cleanupCtx, u, runID, status, "", reason)
}

func contentText(blocks []ai.ContentBlock) string {
	var value strings.Builder
	for _, block := range blocks {
		value.WriteString(block.Text)
	}

	return value.String()
}

func invocationBytes(result ai.InvocationResult) int {
	value, _ := json.Marshal(result)
	return len(value)
}

func outputTokens(result ai.InvocationResult) int {
	bytes := 0
	for _, block := range result.Content {
		bytes += len(block.Text)
	}

	for _, call := range result.ToolCalls {
		bytes += len(call.ID) + len(call.Name) + len(call.Arguments)
	}

	return bytes
}

func invocationRequestBytes(request ai.InvocationRequest) int {
	value, _ := json.Marshal(request)
	return len(value)
}

func parseIDs(request ai.InvocationRequest) (uuid.UUID, uuid.UUID, error) {
	invocationID, err := uuid.Parse(request.InvocationID)
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("invalid invocation identity: %w", err)
	}

	attemptID, err := uuid.Parse(request.AttemptID)
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("invalid attempt identity: %w", err)
	}

	return invocationID, attemptID, nil
}

func cloneCalls(calls []ai.ToolCall) []ai.ToolCall {
	copyCalls := make([]ai.ToolCall, len(calls))
	for i, call := range calls {
		copyCalls[i] = call
		copyCalls[i].Arguments = append(json.RawMessage(nil), call.Arguments...)
	}

	return copyCalls
}

func utf8Text(value string) bool { return utf8.ValidString(value) && !strings.ContainsRune(value, 0) }
