package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Glioh/lambda/apps/api/internal/agent/internal/agentdb"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// Durable execution (ADR 0017). Each operation below is one idempotent activity that a Temporal
// workflow sequences. Every activity re-derives User, Chat and generation from persisted state,
// reconstructs model context from committed attempts and tool results, and replays a committed
// outcome instead of repeating I/O. Nothing here imports Temporal: workflow history only ever
// sees the identifiers, epochs and outcome classes these methods return.

const (
	maxDurableRunDuration = 10 * time.Minute
	// maxDurableStepAttempts bounds paid re-invocation of one step after an unknown outcome.
	maxDurableStepAttempts = 2
)

var (
	// ErrDurableEpoch rejects an activity from a superseded workflow execution or attempt.
	ErrDurableEpoch = errors.New("durable run epoch is stale")
	// ErrExecutorLost is the cancellation cause a durable worker sets on shutdown: the activity is
	// abandoned for another worker, so no interrupted terminal outcome is recorded.
	ErrExecutorLost             = errors.New("durable executor lost")
	errDurableAttemptsExhausted = errors.New("durable step attempts exhausted")
	// ErrDurableNotPrepared means the run was never bound to durable execution.
	ErrDurableNotPrepared = errors.New("agent run is not durable")
)

// DurableClaim is the result of binding a workflow execution to a run.
type DurableClaim struct {
	Epoch    int64
	MaxSteps int16
	Deadline time.Time
}

// DurableStep is the history-safe outcome of one model step.
type DurableStep struct {
	// Terminal reports that the run reached a terminal state in this step.
	Terminal bool
	// AwaitApproval is the expiry of a pending approval the step's dispatch is waiting for.
	AwaitApproval time.Time
	// Calls is the number of tool calls the step's committed result requests.
	Calls int
	// AwaitCode reports that dispatch stopped before a Code Mode call, which runs in its own
	// activity.
	AwaitCode bool
}

// PrepareDurable binds a started, not yet executed run to durable execution and stores its
// task request. Repeating it with the same request is a no-op; a different request is rejected.
//
//nolint:gocognit // Authorization, start-key binding and idempotent insert are one ordered check.
func (s *Service) PrepareDurable(
	ctx context.Context, u user.User, runID uuid.UUID, requestKey string, request []byte,
) (Run, error) {
	if u.ID == uuid.Nil || runID == uuid.Nil || !validKey(requestKey) || len(request) > maxResultBytes {
		return Run{}, ErrInvalidRequest
	}

	run, err := s.Get(ctx, u, runID)
	if err != nil {
		return Run{}, err
	}

	start, err := s.q.GetAgentStart(ctx, agentdb.GetAgentStartParams{UserID: u.ID, RequestKey: requestKey})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Run{}, ErrInvalidRequest
		}

		return Run{}, err
	}

	fingerprint := startFingerprint(run.ChatID, run.ConfigVersion, request)
	if !start.RunID.Valid || start.RunID.UUID != runID || !bytes.Equal(start.Fingerprint, fingerprint[:]) {
		return Run{}, ErrInvalidRequest
	}

	if task, err := decodeTask(request); err != nil || task == "" || !utf8Text(task) || len(task) > maxContentBytes {
		return Run{}, ErrInvalidRequest
	}

	if !s.durableConfig(run.ConfigVersion) {
		return Run{}, ErrInvalidRequest
	}

	stored, err := json.Marshal(json.RawMessage(request))
	if err != nil {
		return Run{}, ErrInvalidRequest
	}

	existing, err := s.q.GetAgentDurableRun(ctx, runID)
	if err == nil {
		if !sameJSON(existing.Request, stored) {
			return Run{}, ErrIdempotencyMismatch
		}

		return run, nil
	}

	if !errors.Is(err, pgx.ErrNoRows) {
		return Run{}, err
	}

	if run.Status != "running" || run.ExecutionClaimed {
		return Run{}, ErrInvalidRequest
	}

	// With billing enabled the detach confirms a quote frozen on the run (ADR 0013, ADR 0017).
	var quote []byte

	if s.billing != nil {
		if quote, err = s.quoteDurable(runID, run.ConfigVersion, stored, time.Now()); err != nil {
			return Run{}, err
		}
	}

	if _, err := s.q.CreateAgentDurableRun(ctx, agentdb.CreateAgentDurableRunParams{
		RunID: runID, UserID: u.ID, Request: stored, Deadline: time.Now().Add(maxDurableRunDuration), Quote: quote,
	}); err != nil {
		return Run{}, err
	}

	existing, err = s.q.GetAgentDurableRun(ctx, runID)
	if err != nil {
		return Run{}, err
	}

	if !sameJSON(existing.Request, stored) {
		return Run{}, ErrIdempotencyMismatch
	}

	return run, nil
}

// ClaimDurable binds the calling workflow execution to the run and advances the fencing epoch.
// It also takes the request-owned execution claim, so a request cannot execute the run too.
func (s *Service) ClaimDurable(ctx context.Context, runID uuid.UUID, workflowRunID string) (DurableClaim, error) {
	if runID == uuid.Nil || workflowRunID == "" || len(workflowRunID) > 128 {
		return DurableClaim{}, ErrInvalidRequest
	}

	owner, err := s.q.GetAgentRunByID(ctx, runID)
	if err != nil {
		return DurableClaim{}, runLookupError(err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return DurableClaim{}, err
	}

	defer func() { _ = tx.Rollback(ctx) }()

	current, err := s.chats.LockAgentPublicationTx(ctx, tx, owner.UserID, owner.ChatID)
	if err != nil {
		return DurableClaim{}, err
	}

	q := s.q.WithTx(tx)

	run, err := q.GetAgentRunForUpdate(ctx, agentdb.GetAgentRunForUpdateParams{ID: runID, UserID: owner.UserID})
	if err != nil {
		return DurableClaim{}, runLookupError(err)
	}

	if run.Status != "running" {
		return DurableClaim{}, ErrRunTerminal
	}

	if current != run.GenerationID {
		return DurableClaim{}, ErrSuperseded
	}

	durable, err := q.GetAgentDurableRunForUpdate(ctx, runID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return DurableClaim{}, ErrDurableNotPrepared
		}

		return DurableClaim{}, err
	}

	if durable.UserID != run.UserID {
		return DurableClaim{}, ErrRunNotFound
	}

	if run.ExecutionClaimed && durable.Epoch == 0 {
		// A request-owned execution claimed this run first; it remains its only executor.
		return DurableClaim{}, ErrInvalidRequest
	}

	if !run.ExecutionClaimed {
		if _, err := q.ClaimAgentExecution(
			ctx, agentdb.ClaimAgentExecutionParams{ID: runID, UserID: run.UserID},
		); err != nil {
			return DurableClaim{}, err
		}
	}

	epoch, err := q.AdvanceAgentDurableEpoch(ctx, agentdb.AdvanceAgentDurableEpochParams{
		RunID: runID, WorkflowRunID: pgtype.Text{String: workflowRunID, Valid: true},
	})
	if err != nil {
		return DurableClaim{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return DurableClaim{}, fmt.Errorf("%w: %w", ErrCommitUnconfirmed, err)
	}

	return DurableClaim{Epoch: epoch, MaxSteps: limitsFor(run.ConfigVersion).attempts, Deadline: durable.Deadline}, nil
}

// githubConfig is the read-only GitHub MCP connector configuration.
const githubConfig = "github-mcp-v1"

// durableConfig reports whether a run configuration may execute durably: every enabled
// configuration, plus the GitHub connector configuration when its connector is wired.
func (s *Service) durableConfig(config string) bool {
	return s.Available() && (s.enabledConfig(config) || config == githubConfig && s.connector != nil)
}

type durableExecutionKey struct{}

// durableExecution marks a context as a durable activity. route is the model route of a step,
// used to bind a recorded continuation to the adapter contract that produced it.
type durableExecution struct {
	route ai.ContinuationRoute
}

// transientDurable reports an error a durable activity should retry rather than record as a
// terminal failure: anything that is not a definite refusal or classified tool outcome, such
// as an unavailable database.
func transientDurable(ctx context.Context, err error) bool {
	if ctx.Value(durableExecutionKey{}) == nil || err == nil || ctx.Err() != nil {
		return false
	}

	if _, ok := errors.AsType[*codeFailure](err); ok {
		return false
	}

	for _, definite := range []error{
		ErrInvalidRequest, ErrIdentityMismatch, ErrToolBackend, ErrToolBudgetExceeded, ErrRunNotFound,
		context.DeadlineExceeded, context.Canceled, ErrSuperseded, ErrRunTerminal,
	} {
		if errors.Is(err, definite) {
			return false
		}
	}

	return true
}

type durableRun struct {
	run     agentdb.AgentRun
	durable agentdb.AgentDurableRun
	user    user.User
	scope   runScope
}

// fenceDurable loads a running durable run and checks the caller's epoch.
func (s *Service) fenceDurable(ctx context.Context, runID uuid.UUID, epoch int64) (durableRun, error) {
	run, err := s.q.GetAgentRunByID(ctx, runID)
	if err != nil {
		return durableRun{}, runLookupError(err)
	}

	durable, err := s.q.GetAgentDurableRun(ctx, runID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return durableRun{}, ErrDurableNotPrepared
		}

		return durableRun{}, err
	}

	if durable.UserID != run.UserID {
		return durableRun{}, ErrRunNotFound
	}

	if run.Status != "running" {
		return durableRun{}, ErrRunTerminal
	}

	if durable.Epoch != epoch {
		return durableRun{}, ErrDurableEpoch
	}

	return durableRun{
		run: run, durable: durable, user: user.User{ID: run.UserID},
		scope: runScope{
			userID: run.UserID, workspaceID: run.ProjectWorkspaceID, chatID: run.ChatID, runID: run.ID,
			generationID: run.GenerationID, configVersion: run.ConfigVersion,
		},
	}, nil
}

type durableStepRecord struct {
	invocationID, attemptID uuid.UUID
	result                  storedInvocation
}

type durableHistory struct {
	messages   []ai.InvocationMessage
	seen       map[string]bool
	eventBytes int
	toolCalls  int
	steps      map[int16]durableStepRecord
}

// history rebuilds model context from committed records for every step before upTo. The
// first completed attempt of a step is authoritative; a later stale attempt is evidence only.
func (s *Service) durableHistory(ctx context.Context, d durableRun, upTo int16) (durableHistory, error) {
	task, err := decodeTask(d.durable.Request)
	if err != nil {
		return durableHistory{}, ErrInvalidRequest
	}

	rows, err := s.q.ListAgentStepAttempts(ctx, d.run.ID)
	if err != nil {
		return durableHistory{}, err
	}

	results, err := s.q.ListAgentCompletedToolResults(ctx, d.run.ID)
	if err != nil {
		return durableHistory{}, err
	}

	toolResults := make(map[string]json.RawMessage, len(results))
	for _, r := range results {
		toolResults[r.InvocationID.String()+"\x00"+r.ProviderCallID] = r.Result
	}

	h := durableHistory{
		messages: []ai.InvocationMessage{{Role: ai.RoleUser, Content: task}},
		seen:     map[string]bool{}, steps: map[int16]durableStepRecord{},
	}

	for _, row := range rows {
		if row.Outcome != "completed" || h.steps[row.StepNumber].attemptID != uuid.Nil {
			continue
		}

		var stored storedInvocation
		if err := json.Unmarshal(row.Result, &stored); err != nil {
			return durableHistory{}, ErrIdentityMismatch
		}

		h.steps[row.StepNumber] = durableStepRecord{
			invocationID: row.InvocationID, attemptID: row.AttemptID, result: stored,
		}
	}

	for step := int16(1); step < upTo; step++ {
		record, ok := h.steps[step]
		if !ok || record.result.Stop != ai.StopToolCalls {
			return durableHistory{}, ErrIdentityMismatch
		}

		h.messages = append(h.messages, ai.InvocationMessage{
			Role: ai.RoleAssistant, Content: contentText(record.result.Content),
			ToolCalls: cloneCalls(record.result.ToolCalls),
		})
		h.toolCalls += len(record.result.ToolCalls)
		h.eventBytes += len(contentText(record.result.Content))

		for _, call := range record.result.ToolCalls {
			value, ok := toolResults[record.invocationID.String()+"\x00"+call.ID]
			if !ok {
				return durableHistory{}, ErrIdentityMismatch
			}

			h.seen[call.Name+"\x00"+string(call.Arguments)] = true
			h.eventBytes += len(value)
			h.messages = append(h.messages, ai.InvocationMessage{
				Role:       ai.RoleTool,
				ToolResult: &ai.ToolResult{CallID: call.ID, Value: append(json.RawMessage(nil), value...)},
			})
		}
	}

	return h, nil
}

func durableInvocationID(runID uuid.UUID, step int16) uuid.UUID {
	return uuid.NewSHA1(runID, []byte("agent-durable-invocation:"+strconv.Itoa(int(step))))
}

// StepDurable runs or replays model step `step`. A committed result is replayed without a model
// call. An attempt that started but never recorded is unknown: it is never treated as success,
// and at most maxDurableStepAttempts invocations are made for one step. Context is offloaded to
// Artifacts under stable identities and opaque continuation is reloaded from PostgreSQL, so a
// retried step rebuilds the identical request before any paid call.
//
//nolint:gocognit,gocyclo // The replay, context, unknown-attempt and record paths are one ordered protocol.
func (s *Service) StepDurable(
	ctx context.Context, runID uuid.UUID, epoch int64, step int16,
	modelFor func(request []byte) (ai.InvocationModel, error),
) (DurableStep, error) {
	if modelFor == nil || step < 1 {
		return DurableStep{}, ErrInvalidRequest
	}

	d, err := s.fenceDurable(ctx, runID, epoch)
	if err != nil {
		return DurableStep{}, err
	}

	model, err := modelFor(d.durable.Request)
	if err != nil || model == nil {
		return s.durableTerminal(ctx, d, "failed", "invalid_config")
	}

	// A billed deployment never makes a paid call for a run that was not quoted (prepared
	// before billing was enabled); only the free scripted model may run it.
	if _, scripted := model.(ScriptedModel); s.billing != nil && len(d.durable.Quote) == 0 && !scripted {
		return s.durableTerminal(ctx, d, "failed", "billing_unavailable")
	}

	limits := limitsFor(d.run.ConfigVersion)
	if step > limits.attempts {
		return s.durableTerminal(ctx, d, "budget_exhausted", "model_invocations")
	}

	if time.Now().After(d.durable.Deadline) {
		return s.durableTerminal(ctx, d, "failed", "deadline")
	}

	h, err := s.durableHistory(ctx, d, step)
	if err != nil {
		return DurableStep{}, err
	}

	if record, ok := h.steps[step]; ok {
		return s.replayDurableStep(ctx, d, record)
	}

	// Retries consume the run's invocation budget; stop before a model call that cannot record.
	if recorded, err := s.q.CountAgentAttempts(ctx, runID); err != nil {
		return DurableStep{}, err
	} else if recorded >= int32(limits.attempts) {
		return s.durableTerminal(ctx, d, "budget_exhausted", "model_invocations")
	}

	attempts, err := s.q.ListAgentDurableAttempts(
		ctx, agentdb.ListAgentDurableAttemptsParams{RunID: runID, StepNumber: step},
	)
	if err != nil {
		return DurableStep{}, err
	}

	for _, a := range attempts {
		if a.State == "started" {
			if err := s.q.MarkAgentDurableAttempt(ctx, agentdb.MarkAgentDurableAttemptParams{
				RunID: runID, AttemptID: a.AttemptID, State: "unknown",
			}); err != nil {
				return DurableStep{}, err
			}
		}
	}

	if len(attempts) >= maxDurableStepAttempts {
		return s.durableTerminal(ctx, d, "incomplete", "invocation_unknown")
	}

	route := modelRoute(model)

	continuation, recordedRoute, err := s.durableContinuation(ctx, d, h, step)
	if errors.Is(err, errContinuation) {
		return s.durableTerminal(ctx, d, "incomplete", "continuation_lost")
	}

	if err != nil {
		return DurableStep{}, err
	}

	// Opaque state resumes only on the exact route that produced it.
	if continuation != nil && recordedRoute != route {
		return s.durableTerminal(ctx, d, "incomplete", "unsupported_continuation")
	}

	stepCtx, cancel := context.WithDeadline(
		context.WithValue(ctx, durableExecutionKey{}, durableExecution{route: route}), d.durable.Deadline,
	)
	defer cancel()

	if d.run.ConfigVersion == githubConfig {
		stepCtx = context.WithValue(stepCtx, connectorBudgetKey{}, &connectorBudget{})
	}

	tools, err := s.DiscoverTools(stepCtx, d.user, runID, "", maxDiscoveryPage)
	if err != nil {
		return DurableStep{}, err
	}

	definitions := make([]ai.ToolDefinition, 0, len(tools.Tools))
	for _, tool := range tools.Tools {
		if tool.Name == contextReadTool {
			continue
		}

		definitions = append(definitions, ai.ToolDefinition{
			Name:        tool.Name,
			Description: tool.Description,
			Parameters:  append(json.RawMessage(nil), tool.InputSchema...),
		})
	}

	attemptID := uuid.New()
	request := ai.InvocationRequest{
		InvocationID: durableInvocationID(runID, step).String(),
		AttemptID:    attemptID.String(),
		Messages:     h.messages,
		Tools:        definitions,
		MaxTokens:    maxOutputTokens,
		Deadline:     d.durable.Deadline.UTC(),
	}

	// Context is prepared (and offloaded) before the attempt is recorded as started, so a
	// failed or retried publication never consumes one of the step's paid attempts.
	inputContext := &runContext{scope: d.scope, route: route, continuation: continuation, durable: true}

	request, err = s.prepareContext(stepCtx, inputContext, request, limits.inputBytes)
	if errors.Is(err, errContextBudget) {
		return s.durableTerminal(ctx, d, "budget_exhausted", "input_tokens")
	}

	if transientDurable(stepCtx, err) {
		return DurableStep{}, err
	}

	if errors.Is(err, ErrRunTerminal) || errors.Is(err, ErrSuperseded) {
		return DurableStep{}, err
	}

	if err != nil {
		return s.durableTerminal(ctx, d, "failed", "context_unavailable")
	}

	if err := s.admitDurableInvocation(ctx, d, attemptID); err != nil {
		if errors.Is(err, errBillingRefused) {
			return s.durableTerminal(ctx, d, "budget_exhausted", "billing")
		}

		return DurableStep{}, err
	}

	if err := s.startDurableAttempt(ctx, d, step, attemptID); err != nil {
		if errors.Is(err, errDurableAttemptsExhausted) {
			return s.durableTerminal(ctx, d, "incomplete", "invocation_unknown")
		}

		return DurableStep{}, err
	}

	result, _, terminal, err := s.runStep(
		stepCtx, d.user, runID, step, request, model, h.toolCalls, h.eventBytes, limits, inputContext,
	)
	if err != nil {
		return DurableStep{}, err
	}

	if markErr := s.q.MarkAgentDurableAttempt(ctx, agentdb.MarkAgentDurableAttemptParams{
		RunID: runID, AttemptID: attemptID, State: "recorded",
	}); markErr != nil && ctx.Err() == nil {
		return DurableStep{}, markErr
	}

	if terminal != nil {
		return DurableStep{Terminal: true}, nil
	}

	record := durableStepRecord{
		invocationID: durableInvocationID(runID, step), attemptID: attemptID,
		result: storedInvocation{Content: result.Content, ToolCalls: result.ToolCalls, Stop: result.Stop},
	}

	return s.replayDurableStep(ctx, d, record)
}

// durableContinuation reloads the opaque continuation the previous step's authoritative attempt
// recorded. Its digest is part of that attempt's committed result, so a missing or altered row is
// detected (errContinuation) instead of silently resuming without provider state.
func (s *Service) durableContinuation(
	ctx context.Context, d durableRun, h durableHistory, step int16,
) (*ai.Continuation, ai.ContinuationRoute, error) {
	previous, ok := h.steps[step-1]
	if !ok || previous.result.ContinuationDigest == "" {
		return nil, ai.ContinuationRoute{}, nil
	}

	row, err := s.q.GetAgentDurableContinuation(ctx, agentdb.GetAgentDurableContinuationParams{
		RunID: d.run.ID, AttemptID: previous.attemptID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ai.ContinuationRoute{}, errContinuation
	}

	if err != nil {
		return nil, ai.ContinuationRoute{}, err
	}

	value := &ai.Continuation{
		Provider: row.RouteProvider, Version: row.RouteVersion, Bytes: append([]byte{}, row.State...),
	}
	if continuationDigest(value) != previous.result.ContinuationDigest {
		return nil, ai.ContinuationRoute{}, errContinuation
	}

	return value, ai.ContinuationRoute{
		Provider: row.RouteProvider, Model: row.RouteModel, Version: row.RouteVersion,
	}, nil
}

// recordDurableContinuation stores an accepted continuation in the transaction that records its
// attempt. Only durable steps call it with a route; request-owned runs keep continuation in memory.
func recordDurableContinuation(
	ctx context.Context, q *agentdb.Queries, runID, attemptID uuid.UUID, outcome string, value *ai.Continuation,
) error {
	marker, ok := ctx.Value(durableExecutionKey{}).(durableExecution)
	if !ok || outcome != "completed" || value == nil {
		return nil
	}

	route := marker.route
	if route.Provider == "" || route.Model == "" || route.Version == "" || value.Provider != route.Provider ||
		value.Version != route.Version || len(value.Bytes) > maxResultBytes {
		return ErrInvalidRequest
	}

	return q.CreateAgentDurableContinuation(ctx, agentdb.CreateAgentDurableContinuationParams{
		RunID: runID, AttemptID: attemptID, RouteProvider: route.Provider, RouteModel: route.Model,
		RouteVersion: route.Version, State: append([]byte{}, value.Bytes...),
	})
}

func (s *Service) startDurableAttempt(ctx context.Context, d durableRun, step int16, attemptID uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}

	defer func() { _ = tx.Rollback(ctx) }()

	q := s.q.WithTx(tx)

	locked, err := q.GetAgentDurableRunForUpdate(ctx, d.run.ID)
	if err != nil {
		return err
	}

	if locked.Epoch != d.durable.Epoch {
		return ErrDurableEpoch
	}

	// Recount under the durable row lock: concurrent deliveries of one step (a zombie attempt
	// after a heartbeat timeout) together never exceed maxDurableStepAttempts invocations.
	existing, err := q.ListAgentDurableAttempts(
		ctx, agentdb.ListAgentDurableAttemptsParams{RunID: d.run.ID, StepNumber: step},
	)
	if err != nil {
		return err
	}

	if len(existing) >= maxDurableStepAttempts {
		return errDurableAttemptsExhausted
	}

	if err := q.CreateAgentDurableAttempt(ctx, agentdb.CreateAgentDurableAttemptParams{
		RunID: d.run.ID, AttemptID: attemptID, StepNumber: step, Epoch: locked.Epoch,
	}); err != nil {
		return err
	}

	return tx.Commit(ctx)
}

// replayDurableStep turns a committed step result into its outcome. A final result is published
// through the idempotent Finalize (stable publication identity), so a replay never appends twice.
func (s *Service) replayDurableStep(ctx context.Context, d durableRun, record durableStepRecord) (DurableStep, error) {
	switch record.result.Stop {
	case ai.StopFinal:
		if contentText(record.result.Content) == "" {
			return s.durableTerminal(ctx, d, "incomplete", "empty_final")
		}

		if _, err := s.Finalize(ctx, d.user, d.run.ID, "succeeded", contentText(record.result.Content)); err != nil &&
			!errors.Is(err, ErrRunTerminal) && !errors.Is(err, ErrSuperseded) {
			return DurableStep{}, err
		}

		return DurableStep{Terminal: true}, nil
	case ai.StopToolCalls:
		return DurableStep{Calls: len(record.result.ToolCalls)}, nil
	default:
		return s.durableTerminal(ctx, d, "incomplete", "incomplete_invocation")
	}
}

func (s *Service) durableTerminal(ctx context.Context, d durableRun, status, reason string) (DurableStep, error) {
	if _, err := s.finish(ctx, d.user, d.run.ID, status, reason); err != nil &&
		!errors.Is(err, ErrRunTerminal) && !errors.Is(err, ErrSuperseded) {
		return DurableStep{}, err
	}

	return DurableStep{Terminal: true}, nil
}

// DispatchDurable dispatches the tool calls of committed step `step` through the shared trusted
// boundary. Completed calls replay their committed results. A call whose reservation exists
// without a result may have reached its backend: that is an unknown effect, finalized as
// incomplete rather than re-executed (AH7.2 adds reconciliation per effect class).
//
// A Code Mode call is not executed here: dispatch stops before it with AwaitCode and the
// workflow runs it in its own activity (CodeDurable), then dispatches the rest.
func (s *Service) DispatchDurable(ctx context.Context, runID uuid.UUID, epoch int64, step int16) (DurableStep, error) {
	return s.dispatchDurableStep(ctx, runID, epoch, step, false)
}

//nolint:gocognit // Ordered dispatch with approval and Code Mode hand-offs.
func (s *Service) dispatchDurableStep(
	ctx context.Context, runID uuid.UUID, epoch int64, step int16, code bool,
) (DurableStep, error) {
	ctx = context.WithValue(ctx, durableExecutionKey{}, durableExecution{})

	d, err := s.fenceDurable(ctx, runID, epoch)
	if err != nil {
		return DurableStep{}, err
	}

	if d.run.ConfigVersion == githubConfig {
		ctx = context.WithValue(ctx, connectorBudgetKey{}, &connectorBudget{})
	}

	h, err := s.durableHistory(ctx, d, step)
	if err != nil {
		return DurableStep{}, err
	}

	record, ok := h.steps[step]
	if !ok || record.result.Stop != ai.StopToolCalls {
		return DurableStep{}, ErrIdentityMismatch
	}

	request := ai.InvocationRequest{InvocationID: record.invocationID.String(), AttemptID: record.attemptID.String()}

	// Calls dispatch in order. An approval-gated write stops the step until its approval is
	// decided or expires; earlier calls replay their committed results on the next attempt.
	seen := make(map[string]bool, len(h.seen))
	maps.Copy(seen, h.seen)

	eventBytes := h.eventBytes

	for _, call := range record.result.ToolCalls {
		callCtx := ctx

		if call.Name == writeToolName && d.run.ConfigVersion == WriteConfig {
			granted, wait, err := s.gateWrite(ctx, d, record.invocationID, call)
			if err != nil {
				return DurableStep{}, err
			}

			if granted == nil {
				return DurableStep{AwaitApproval: wait}, nil
			}

			if err := s.extendDurableDispatch(ctx, d, record.invocationID, call.ID); err != nil {
				return DurableStep{}, err
			}

			callCtx = granted
		}

		pending, err := s.pendingCode(ctx, runID, record.invocationID, call)
		if err != nil {
			return DurableStep{}, err
		}

		if pending && !code {
			return DurableStep{AwaitCode: true}, nil
		}

		if pending {
			return s.runDurableCode(callCtx, d, record, request, call, seen, eventBytes)
		}

		out, added, err := s.dispatchDurableCall(callCtx, d, record, request, call, seen, eventBytes)
		if err != nil || out.Terminal {
			return out, err
		}

		eventBytes += added
	}

	return DurableStep{}, nil
}

func (s *Service) dispatchDurableCall(
	ctx context.Context, d durableRun, record durableStepRecord, request ai.InvocationRequest,
	call ai.ToolCall, seen map[string]bool, eventBytes int,
) (DurableStep, int, error) {
	for reclaimed := false; ; reclaimed = true {
		attemptSeen := make(map[string]bool, len(seen))
		maps.Copy(attemptSeen, seen)

		_, terminal, added, err := s.dispatchCalls(
			ctx, ctx, d.user, d.run.ID, d.scope, []ai.ToolCall{call}, request, attemptSeen, eventBytes,
		)
		if err == nil {
			maps.Copy(seen, attemptSeen)

			return DurableStep{Terminal: terminal != nil}, added, nil
		}

		if !errors.Is(err, ErrToolInProgress) {
			return DurableStep{}, 0, err
		}

		if !reclaimed {
			ok, reclaimErr := s.reclaimSafeReads(ctx, d, record.invocationID)
			if reclaimErr != nil {
				return DurableStep{}, 0, reclaimErr
			}

			if ok {
				continue
			}
		}

		out, err := s.durableTerminal(ctx, d, "incomplete", "tool_effect_unknown")

		return out, 0, err
	}
}

// reclaimSafeReads removes the result-less reservations of a step so their calls can run again,
// but only when every such call is a safe_read tool that was never reclaimed before (AH7.2). Any
// other effect class keeps its reservation and the run ends with an explicit unknown effect.
func (s *Service) reclaimSafeReads(ctx context.Context, d durableRun, invocationID uuid.UUID) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}

	defer func() { _ = tx.Rollback(ctx) }()

	q := s.q.WithTx(tx)

	locked, err := q.GetAgentDurableRunForUpdate(ctx, d.run.ID)
	if err != nil {
		return false, err
	}

	if locked.Epoch != d.durable.Epoch {
		return false, ErrDurableEpoch
	}

	reserved, err := q.ListReservedAgentToolExecutions(
		ctx, agentdb.ListReservedAgentToolExecutionsParams{RunID: d.run.ID, InvocationID: invocationID},
	)
	if err != nil || len(reserved) == 0 {
		return false, err
	}

	for _, r := range reserved {
		tool, ok := s.toolDescriptor(r.ToolName, d.run.ConfigVersion)
		// A safe read may run again; an idempotent write may be re-sent only under its original
		// execution key, which its backend deduplicates. Every other class stays unknown.
		safe := tool.Effect == "read" && tool.RetryClass == "safe_read" ||
			tool.Effect == "external_write" && tool.RetryClass == "idempotent"
		if !ok || tool.Version != r.ToolVersion || !safe {
			return false, nil
		}

		token, err := q.CreateAgentDurableToolReclaim(ctx, agentdb.CreateAgentDurableToolReclaimParams{
			RunID: d.run.ID, InvocationID: invocationID, ProviderCallID: r.ProviderCallID,
			Epoch: locked.Epoch, PreviousExecutionID: r.ExecutionID,
		})
		if err != nil {
			return false, err
		}

		if token == 0 {
			return false, nil
		}

		if _, err := q.DeleteReservedAgentToolExecution(ctx, agentdb.DeleteReservedAgentToolExecutionParams{
			RunID: d.run.ID, InvocationID: invocationID, ProviderCallID: r.ProviderCallID, ExecutionID: r.ExecutionID,
		}); err != nil {
			return false, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("%w: %w", ErrCommitUnconfirmed, err)
	}

	return true, nil
}

// FinishDurable records a terminal outcome decided by the workflow (deadline, step budget,
// cancellation or a lost workflow). It is idempotent and never overrides an earlier terminal.
func (s *Service) FinishDurable(ctx context.Context, runID uuid.UUID, status, reason string) error {
	run, err := s.q.GetAgentRunByID(ctx, runID)
	if err != nil {
		return runLookupError(err)
	}

	if run.Status != "running" {
		return nil
	}

	_, err = s.finish(ctx, user.User{ID: run.UserID}, runID, status, reason)
	if errors.Is(err, ErrRunTerminal) || errors.Is(err, ErrSuperseded) {
		return nil
	}

	return err
}

// RequestDurableCancel records cancellation intent before the caller signals the workflow, then
// finalizes the run cancelled through the ordinary idempotent Cancel.
func (s *Service) RequestDurableCancel(ctx context.Context, u user.User, runID uuid.UUID) (Run, error) {
	if _, err := s.Get(ctx, u, runID); err != nil {
		return Run{}, err
	}

	if err := s.q.RequestAgentDurableCancel(ctx, runID); err != nil {
		return Run{}, err
	}

	return s.Cancel(ctx, u, runID)
}

// StaleDurableRun is a durable run still running whose workflow should be checked.
type StaleDurableRun struct {
	RunID         uuid.UUID
	WorkflowRunID string
	Deadline      time.Time
}

// StaleDurableRuns lists running durable runs not updated for staleAfter (database clock), oldest
// first.
func (s *Service) StaleDurableRuns(
	ctx context.Context,
	staleAfter time.Duration,
	batch int32,
) ([]StaleDurableRun, error) {
	rows, err := s.q.ListOrphanedAgentDurableRuns(
		ctx, agentdb.ListOrphanedAgentDurableRunsParams{StaleSeconds: staleAfter.Seconds(), Batch: batch},
	)
	if err != nil {
		return nil, err
	}

	out := make([]StaleDurableRun, 0, len(rows))
	for _, r := range rows {
		out = append(out, StaleDurableRun{RunID: r.RunID, WorkflowRunID: r.WorkflowRunID.String, Deadline: r.Deadline})
	}

	return out, nil
}
