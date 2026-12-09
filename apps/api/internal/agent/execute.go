package agent

import (
	"bytes"
	"context"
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
	"github.com/Glioh/lambda/apps/api/internal/user"
)

const (
	maxRunDuration      = time.Minute
	maxEventPayload     = 128 << 10
	maxToolResultBytes  = 32 << 10
	cleanupTimeout      = 3 * time.Second
	mockToolName        = "mock.v1.read"
	mockToolDescription = "Read one fixed, run-scoped mock resource."
)

type runScope struct {
	userID, chatID, runID, generationID uuid.UUID
	configVersion                       string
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
) (Run, error) {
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

	if run.ConfigVersion != "mock-v1" {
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

	scope := runScope{
		userID: run.UserID, chatID: run.ChatID, runID: run.ID,
		generationID: run.GenerationID, configVersion: run.ConfigVersion,
	}
	messages := []ai.InvocationMessage{{Role: ai.RoleUser, Content: task}}
	seenTools := map[string]bool{}
	eventBytes := 0

	for step := int16(1); step <= maxModelAttempts; step++ {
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

		if attempts >= maxModelAttempts {
			return s.finish(runCtx, u, runID, "budget_exhausted", "model_invocations")
		}

		tools, err := s.DiscoverTools(runCtx, u, runID, "", maxDiscoveryPage)
		if err != nil {
			return Run{}, err
		}

		definitions := make([]ai.ToolDefinition, 0, len(tools.Tools))
		for _, tool := range tools.Tools {
			definitions = append(definitions, ai.ToolDefinition{
				Name: tool.Name, Description: tool.Description,
				Parameters: append(json.RawMessage(nil), tool.InputSchema...),
			})
		}

		request := ai.InvocationRequest{
			InvocationID: uuid.NewString(),
			AttemptID:    uuid.NewString(),
			Messages:     messages,
			Tools:        definitions,
			MaxTokens:    maxOutputTokens,
			Deadline:     deadline,
		}
		if inputTokens(request) > maxInputTokens {
			return s.finish(runCtx, u, runID, "budget_exhausted", "input_tokens")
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
		)
		if err != nil {
			return Run{}, err
		}

		if terminal != nil {
			return *terminal, nil
		}

		eventBytes += payloadBytes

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

	active := &activeExecution{cancel: cancel}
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
) (ai.InvocationResult, int, *Run, error) {
	result, invokeErr := model.Invoke(ctx, request)
	if result.Usage.Certainty == "" {
		result.Usage.Certainty = ai.UsageUnknown
	}

	payloadBytes := invocationBytes(result)
	if result.Usage.Input > maxInputTokens || result.Usage.Output > maxOutputTokens ||
		payloadBytes > maxResultBytes || outputTokens(result) > maxOutputTokens || eventBytes+payloadBytes > maxEventPayload {
		run, err := s.finish(ctx, u, runID, "budget_exhausted", "output")
		return ai.InvocationResult{}, 0, &run, err
	}

	if priorCalls+len(result.ToolCalls) > maxToolCalls {
		run, err := s.finish(ctx, u, runID, "budget_exhausted", "tool_calls")
		return ai.InvocationResult{}, 0, &run, err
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

func (s *Service) dispatchCalls(
	runCtx, requestCtx context.Context,
	u user.User,
	runID uuid.UUID,
	scope runScope,
	calls []ai.ToolCall,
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

		fingerprint := call.Name + "\x00" + string(call.Arguments)
		if seen[fingerprint] {
			run, err := s.finish(runCtx, u, runID, "incomplete", "no_progress")
			return nil, &run, 0, err
		}

		seen[fingerprint] = true

		value, err := dispatchMock(scope, call)
		if err != nil {
			run, finishErr := s.finish(runCtx, u, runID, "failed", "tool_error")
			return nil, &run, 0, finishErr
		}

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

	if current != scope.generationID || run.UserID != scope.userID || run.ChatID != scope.chatID ||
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

	if run.GenerationID != expected.GenerationID || run.ConfigVersion != "mock-v1" ||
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

func dispatchMock(scope runScope, call ai.ToolCall) (json.RawMessage, error) {
	if scope.userID == uuid.Nil || scope.chatID == uuid.Nil || scope.runID == uuid.Nil ||
		scope.configVersion != "mock-v1" ||
		call.Name != mockToolName ||
		len(call.Arguments) == 0 ||
		len(call.Arguments) > maxToolArgsBytes {
		return nil, ErrInvalidRequest
	}

	decoder := json.NewDecoder(bytes.NewReader(call.Arguments))

	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, ErrInvalidRequest
	}

	var key string

	seenKey := false

	for decoder.More() {
		field, err := decoder.Token()
		if err != nil || field != "key" || seenKey {
			return nil, ErrInvalidRequest
		}

		seenKey = true

		if err := decoder.Decode(&key); err != nil {
			return nil, ErrInvalidRequest
		}
	}

	if _, err := decoder.Token(); err != nil || !seenKey {
		return nil, ErrInvalidRequest
	}

	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, ErrInvalidRequest
	}

	if key != "alpha" && key != "beta" {
		return nil, ErrInvalidRequest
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

// Mock token accounting treats each serialized byte as one unit so missing usage is never free.
func inputTokens(request ai.InvocationRequest) int { return invocationRequestBytes(request) }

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
