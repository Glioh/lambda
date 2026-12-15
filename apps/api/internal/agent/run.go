// Package agent persists the internal mock-only AH1 run lifecycle. It owns run and
// invocation state; Chat remains the owner of authorization and publication.
package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/agent/internal/agentdb"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/artifact"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/telemetry"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

const (
	maxResultBytes   = 64 << 10
	maxContentBytes  = 32 << 10
	maxToolArgsBytes = 64 << 10
	maxInputTokens   = 2048
	maxOutputTokens  = 1024
	maxToolCalls     = 4
	maxModelAttempts = 2
)

var (
	// ErrInvalidRequest rejects malformed, over-limit, or unsupported run state.
	ErrInvalidRequest = errors.New("invalid agent run request")
	// ErrIdempotencyMismatch rejects a key repeated with different start input.
	ErrIdempotencyMismatch = errors.New("agent start key reused with different input")
	// ErrIdentityMismatch rejects persisted invocation identities reused with new input.
	ErrIdentityMismatch = errors.New("agent invocation identity reused with different input")
	// ErrRunNotFound hides whether another User owns a run.
	ErrRunNotFound = errors.New("agent run not found")
	// ErrRunTerminal means no more invocation records can be added to the run.
	ErrRunTerminal = errors.New("agent run is already terminal")
	// ErrSuperseded means a newer Chat publication generation replaced the run.
	ErrSuperseded = errors.New("agent run was superseded")
	// ErrCommitUnconfirmed means the caller must read authoritative state before retrying.
	ErrCommitUnconfirmed = errors.New("agent state commit outcome is unconfirmed")
	// ErrToolInProgress means an identical logical call already has a durable reservation.
	ErrToolInProgress = errors.New("agent tool execution outcome is unconfirmed")
	// ErrToolBudgetExceeded limits actual backend admissions per run.
	ErrToolBudgetExceeded = errors.New("agent tool execution budget exhausted")
	// ErrToolBackend reports a failed tool backend without exposing its error text.
	ErrToolBackend = errors.New("agent tool backend failed")
)

type storedUsage struct {
	Certainty   ai.UsageCertainty `json:"certainty"`
	Input       int64             `json:"input"`
	Output      int64             `json:"output"`
	Provider    string            `json:"provider,omitempty"`
	Raw         json.RawMessage   `json:"raw,omitempty"`
	CachedInput *int64            `json:"cached_input,omitempty"`
	InputKnown  bool              `json:"input_known,omitempty"`
	OutputKnown bool              `json:"output_known,omitempty"`
}

type storedInvocation struct {
	InvocationID       string            `json:"invocation_id"`
	AttemptID          string            `json:"attempt_id"`
	Content            []ai.ContentBlock `json:"content,omitempty"`
	ToolCalls          []ai.ToolCall     `json:"tool_calls,omitempty"`
	Stop               ai.StopReason     `json:"stop"`
	RawStop            string            `json:"raw_stop,omitempty"`
	Usage              storedUsage       `json:"usage"`
	ContinuationDigest string            `json:"continuation_sha256,omitempty"`
}

// Run is the authorized, persisted state visible to the owning User.
type Run struct {
	ID                 uuid.UUID
	UserID             uuid.UUID
	ProjectWorkspaceID uuid.UUID
	ChatID             uuid.UUID
	GenerationID       uuid.UUID
	ConfigVersion      string
	Status             string
	ExecutionClaimed   bool
	TerminalResult     json.RawMessage
	PublicationID      uuid.NullUUID
}

// Service stores request-owned agent run state. No provider or tool call runs in a
// transaction; this service only records their outcomes.
type Service struct {
	controls              atomic.Pointer[Controls]
	metrics               operationCounters
	pool                  *pgxpool.Pool
	chats                 *chat.Service
	q                     *agentdb.Queries
	mockBackend           func(context.Context, runScope, ai.ToolCall) (json.RawMessage, error)
	connector             toolConnector
	codeSandbox           *sandbox.Service
	contextArtifacts      *artifact.Service
	evaluationTools       bool
	publicEvaluationTools bool
	activeMu              sync.Mutex
	activeRuns            map[uuid.UUID]*activeExecution
	releaser              RunReleaser
	writeBackend          WriteBackend
	billing               *usage.Service
	billingPlan           DurableBillingPlan
}

// RunReleaser frees run-owned external resources, such as a sandbox, once a run is terminal.
// Release must be idempotent. A failure is recorded by the releaser itself for retry; the
// terminal run outcome never depends on it.
type RunReleaser interface {
	ReleaseRun(ctx context.Context, runID uuid.UUID) error
}

// SetRunReleaser registers the releaser called after a run becomes terminal, including
// cancellation and supersession. Call it once before the Service handles requests.
func (s *Service) SetRunReleaser(r RunReleaser) { s.releaser = r }

type activeExecution struct {
	cancel  context.CancelFunc
	started time.Time
}

// NewService binds run storage to its Chat owner.
func NewService(pool *pgxpool.Pool, chats *chat.Service) *Service {
	return &Service{
		pool: pool, chats: chats, q: agentdb.New(pool), mockBackend: dispatchMock,
		activeRuns: make(map[uuid.UUID]*activeExecution),
	}
}

// Start admits a mock-only run against an existing Chat. Agent runs never spend Credits,
// create prompt Messages or claim ordinary Chat completions.
func (s *Service) Start(
	ctx context.Context,
	u user.User,
	chatID uuid.UUID,
	key, configVersion string,
	request []byte,
) (Run, bool, error) {
	if u.ID == uuid.Nil || chatID == uuid.Nil || !validKey(key) || !validConfig(configVersion) ||
		len(request) > maxResultBytes {
		return Run{}, false, ErrInvalidRequest
	}

	if !s.Available() {
		return Run{}, false, ErrInvalidRequest
	}

	fingerprint := startFingerprint(chatID, configVersion, request)

	if err := s.q.DeleteExpiredAgentStartRequests(
		ctx,
		agentdb.DeleteExpiredAgentStartRequestsParams{UserID: u.ID, RequestKey: key},
	); err != nil {
		return Run{}, false, fmt.Errorf("expire agent start requests: %w", err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Run{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := s.q.WithTx(tx)

	claimed, err := q.ClaimAgentStart(
		ctx,
		agentdb.ClaimAgentStartParams{UserID: u.ID, RequestKey: key, Fingerprint: fingerprint[:]},
	)
	if err != nil {
		return Run{}, false, fmt.Errorf("claim agent start: %w", err)
	}

	if claimed == 0 {
		return replayStart(ctx, tx, q, u.ID, key, fingerprint)
	}

	if !s.enabledConfig(configVersion) {
		return Run{}, false, ErrInvalidRequest
	}

	generationID, runID := uuid.New(), uuid.New()

	workspaceID, err := s.chats.BeginAgentGenerationTx(ctx, tx, u.ID, chatID, generationID)
	if err != nil {
		return Run{}, false, err
	}

	r, err := q.CreateAgentRun(ctx, agentdb.CreateAgentRunParams{
		ID: runID, UserID: u.ID, ProjectWorkspaceID: workspaceID, ChatID: chatID,
		GenerationID: generationID, ConfigVersion: configVersion,
	})
	if err != nil {
		return Run{}, false, fmt.Errorf("create agent run: %w", err)
	}

	if err := q.CompleteAgentStart(ctx, agentdb.CompleteAgentStartParams{
		ChatID: uuid.NullUUID{UUID: chatID, Valid: true}, RunID: uuid.NullUUID{UUID: runID, Valid: true},
		UserID: u.ID, RequestKey: key,
	}); err != nil {
		return Run{}, false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return s.reconcileStart(ctx, u.ID, key, fingerprint, err)
	}

	telemetry.Start(false)

	return fromDB(r), false, nil
}

func startFingerprint(chatID uuid.UUID, configVersion string, request []byte) [32]byte {
	canonical, _ := json.Marshal(struct {
		Operation     string    `json:"operation"`
		ChatID        uuid.UUID `json:"chat_id"`
		ConfigVersion string    `json:"config_version"`
		Request       []byte    `json:"request"`
	}{"agent-start", chatID, configVersion, request})

	return sha256.Sum256(canonical)
}

func replayStart(
	ctx context.Context,
	tx pgx.Tx,
	q *agentdb.Queries,
	userID uuid.UUID,
	key string,
	fingerprint [32]byte,
) (Run, bool, error) {
	record, err := q.GetAgentStart(ctx, agentdb.GetAgentStartParams{UserID: userID, RequestKey: key})
	if err != nil {
		return Run{}, false, err
	}

	if !bytes.Equal(record.Fingerprint, fingerprint[:]) {
		return Run{}, false, ErrIdempotencyMismatch
	}

	if !record.RunID.Valid {
		return Run{}, false, errors.New("agent start claim has no committed run")
	}

	r, err := q.GetAgentRun(ctx, agentdb.GetAgentRunParams{ID: record.RunID.UUID, UserID: userID})
	if err != nil {
		return Run{}, false, runLookupError(err)
	}

	if err := tx.Commit(ctx); err != nil {
		return Run{}, false, err
	}

	telemetry.Start(true)

	return fromDB(r), true, nil
}

// RecordAttempt stores the complete validated semantic result before a caller may
// dispatch any of its tool calls. Failed outcomes use safe error codes, never provider text.
//
//nolint:gocognit,nestif // Validation and one-transaction identity reconciliation are the record protocol.
func (s *Service) RecordAttempt(
	ctx context.Context, u user.User, runID, invocationID, attemptID uuid.UUID,
	stepNumber int16, request ai.InvocationRequest, result ai.InvocationResult, callErr error,
) (bool, error) {
	if u.ID == uuid.Nil || runID == uuid.Nil || invocationID == uuid.Nil || attemptID == uuid.Nil ||
		request.InvocationID != invocationID.String() || request.AttemptID != attemptID.String() ||
		result.InvocationID != invocationID.String() || result.AttemptID != attemptID.String() ||
		stepNumber < 1 || stepNumber > 4 {
		return false, ErrInvalidRequest
	}

	run, err := s.q.GetAgentRun(ctx, agentdb.GetAgentRunParams{ID: runID, UserID: u.ID})
	if err != nil {
		return false, runLookupError(err)
	}

	limits := limitsFor(run.ConfigVersion)
	if stepNumber > limits.attempts {
		return false, ErrInvalidRequest
	}

	outcome := "completed"
	failureCode := ""

	var persisted []byte

	if callErr != nil || result.Err != nil || result.Cancelled ||
		result.Stop != ai.StopFinal && result.Stop != ai.StopToolCalls && result.Stop != ai.StopLength &&
			result.Stop != ai.StopRefusal {
		switch {
		case result.Cancelled || result.Stop == ai.StopCancelled || errors.Is(callErr, context.Canceled) ||
			errors.Is(result.Err, context.Canceled):
			outcome, failureCode = "cancelled", "cancelled"
		case errors.Is(callErr, context.DeadlineExceeded) || errors.Is(result.Err, context.DeadlineExceeded):
			outcome, failureCode = "failed", "deadline"
		case callErr != nil || result.Err != nil || result.Stop == ai.StopFailed:
			outcome, failureCode = "failed", "provider_error"
		case result.Stop == ai.StopIncomplete:
			outcome, failureCode = "unknown", "incomplete"
		default:
			outcome, failureCode = "unknown", "unknown_stop"
		}
	} else {
		if !validResultSize(result) {
			return false, ErrInvalidRequest
		}

		if err := ai.ValidateInvocation(request, result); err != nil {
			return false, fmt.Errorf("invalid completed invocation: %w", err)
		}

		if result.Usage.Input > limits.inputTokens || result.Usage.Output > maxOutputTokens ||
			len(result.ToolCalls) > maxToolCalls {
			return false, ErrInvalidRequest
		}

		for _, call := range result.ToolCalls {
			if len(call.Arguments) > maxToolArgsBytes {
				return false, ErrInvalidRequest
			}
		}

		var err error

		persisted, err = json.Marshal(storedInvocation{
			InvocationID: result.InvocationID, AttemptID: result.AttemptID,
			Content: result.Content, ToolCalls: result.ToolCalls, Stop: result.Stop, RawStop: result.RawStop,
			Usage: storedUsage{
				Certainty:   result.Usage.Certainty,
				Input:       result.Usage.Input,
				Output:      result.Usage.Output,
				Provider:    result.Usage.Provider,
				Raw:         result.Usage.Raw,
				CachedInput: result.Usage.CachedInput,
			}, ContinuationDigest: continuationDigest(result.Continuation),
		})
		if err != nil {
			return false, ErrInvalidRequest
		}

		if len(persisted) > maxResultBytes {
			return false, ErrInvalidRequest
		}

		if len(result.Usage.Raw) > maxResultBytes || len(result.Usage.Raw) != 0 && !json.Valid(result.Usage.Raw) {
			return false, ErrInvalidRequest
		}
	}

	if result.Usage.Input < 0 || result.Usage.Output < 0 || result.Usage.Input > limits.inputTokens ||
		result.Usage.Output > maxOutputTokens {
		return false, ErrInvalidRequest
	}

	if result.Usage.Certainty != ai.UsageFinal && result.Usage.Certainty != ai.UsagePartial &&
		result.Usage.Certainty != ai.UsageUnknown {
		if outcome == "completed" {
			return false, ErrInvalidRequest
		}

		result.Usage.Certainty = ai.UsageUnknown
	}

	if !validRequestSize(request) {
		return false, ErrInvalidRequest
	}

	if result.Usage.CachedInput != nil &&
		(*result.Usage.CachedInput < 0 || *result.Usage.CachedInput > result.Usage.Input) {
		return false, ErrInvalidRequest
	}

	if len(result.Usage.Raw) > 8192 || (len(result.Usage.Raw) > 0 && !json.Valid(result.Usage.Raw)) ||
		len(result.Usage.Provider) > 128 {
		return false, ErrInvalidRequest
	}

	usageDetail, _ := json.Marshal(storedUsage{
		Certainty:   result.Usage.Certainty,
		Input:       result.Usage.Input,
		Output:      result.Usage.Output,
		Provider:    result.Usage.Provider,
		Raw:         result.Usage.Raw,
		CachedInput: result.Usage.CachedInput,
		InputKnown: result.Usage.InputKnown ||
			result.Usage.Certainty == ai.UsageFinal,
		OutputKnown: result.Usage.OutputKnown || result.Usage.Certainty == ai.UsageFinal,
	})

	logicalRequest := request
	logicalRequest.AttemptID = ""

	requestBytes, err := json.Marshal(logicalRequest)
	if err != nil || len(requestBytes) > 1<<20 {
		return false, ErrInvalidRequest
	}

	requestFingerprint := sha256.Sum256(requestBytes)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}

	defer func() { _ = tx.Rollback(ctx) }()

	current, err := s.chats.LockAgentPublicationTx(ctx, tx, u.ID, run.ChatID)
	if err != nil {
		return false, err
	}

	q := s.q.WithTx(tx)

	run, err = q.GetAgentRunForUpdate(ctx, agentdb.GetAgentRunForUpdateParams{ID: runID, UserID: u.ID})
	if err != nil {
		return false, runLookupError(err)
	}

	if run.Status != "running" {
		return false, ErrRunTerminal
	}

	if current != run.GenerationID {
		resultJSON, _ := json.Marshal(struct {
			Outcome string `json:"outcome"`
		}{"superseded"})
		publicationID := publicationID(run)
		if _, err := q.FinishAgentRun(ctx, agentdb.FinishAgentRunParams{
			ID: runID, Status: "superseded",
			TerminalResult: resultJSON, PublicationID: uuid.NullUUID{UUID: publicationID, Valid: true},
		}); err != nil {
			return false, err
		}

		if err := tx.Commit(ctx); err != nil {
			return false, fmt.Errorf("%w: %w", ErrCommitUnconfirmed, err)
		}

		return false, ErrSuperseded
	}

	step, err := q.CreateAgentStep(ctx, agentdb.CreateAgentStepParams{
		RunID: runID, StepNumber: stepNumber, InvocationID: invocationID, RequestFingerprint: requestFingerprint[:],
	})
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}

		step, err = q.GetAgentStepByNumber(
			ctx,
			agentdb.GetAgentStepByNumberParams{RunID: runID, StepNumber: stepNumber},
		)
		if err != nil {
			step, err = q.GetAgentStep(ctx, agentdb.GetAgentStepParams{RunID: runID, InvocationID: invocationID})
			if err != nil {
				return false, ErrIdentityMismatch
			}
		}

		if step.InvocationID != invocationID || step.StepNumber != stepNumber ||
			!bytes.Equal(step.RequestFingerprint, requestFingerprint[:]) {
			return false, ErrIdentityMismatch
		}
	}

	n, err := q.CreateAgentAttempt(ctx, agentdb.CreateAgentAttemptParams{
		ID:             attemptID,
		RunID:          runID,
		GenerationID:   run.GenerationID,
		StepID:         step.ID,
		Outcome:        outcome,
		Result:         persisted,
		FailureCode:    pgtype.Text{String: failureCode, Valid: failureCode != ""},
		UsageCertainty: string(result.Usage.Certainty),
		UsageInput:     result.Usage.Input,
		UsageOutput:    result.Usage.Output, UsageDetail: usageDetail,
	})
	if err != nil {
		return false, err
	}

	if n == 0 {
		previous, err := q.GetAgentAttempt(ctx, agentdb.GetAgentAttemptParams{RunID: runID, ID: attemptID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return false, ErrIdentityMismatch
			}

			return false, err
		}

		if previous.StepID != step.ID || previous.Outcome != outcome ||
			previous.UsageCertainty != string(result.Usage.Certainty) ||
			previous.UsageInput != result.Usage.Input ||
			previous.UsageOutput != result.Usage.Output ||
			previous.FailureCode.String != failureCode ||
			previous.FailureCode.Valid != (failureCode != "") ||
			(!sameJSON(previous.Result, persisted) || !sameJSON(previous.UsageDetail, usageDetail)) {
			return false, ErrIdentityMismatch
		}

		if err := tx.Commit(ctx); err != nil {
			return false, err
		}

		return true, nil
	}

	if err := recordDurableContinuation(ctx, q, runID, attemptID, outcome, result.Continuation); err != nil {
		return false, err
	}

	count, err := q.CountAgentAttempts(ctx, runID)
	if err != nil {
		return false, err
	}

	if count > int32(limits.attempts) {
		return false, ErrInvalidRequest
	}

	toolCalls, err := q.CountAgentToolCalls(ctx, runID)
	if err != nil {
		return false, err
	}

	if int(toolCalls) > maxToolCalls {
		return false, ErrInvalidRequest
	}

	if err := tx.Commit(ctx); err != nil {
		previous, reconcileErr := s.q.GetAgentAttempt(ctx, agentdb.GetAgentAttemptParams{RunID: runID, ID: attemptID})
		if reconcileErr == nil && previous.StepID == step.ID && previous.Outcome == outcome &&
			previous.UsageCertainty == string(result.Usage.Certainty) && previous.UsageInput == result.Usage.Input &&
			previous.UsageOutput == result.Usage.Output && previous.FailureCode.String == failureCode &&
			previous.FailureCode.Valid == (failureCode != "") && sameJSON(previous.Result, persisted) && sameJSON(previous.UsageDetail, usageDetail) {
			return true, nil
		}

		return false, fmt.Errorf("%w: %w", ErrCommitUnconfirmed, err)
	}

	return false, nil
}

// Finalize persists one terminal outcome and, for the current generation, one Chat result.
// Repeating after an uncertain commit returns the stored terminal outcome.
func (s *Service) Finalize(ctx context.Context, u user.User, runID uuid.UUID, status, content string) (Run, error) {
	return s.finalize(ctx, u, runID, status, content, "")
}

func (s *Service) finalize(
	ctx context.Context,
	u user.User,
	runID uuid.UUID,
	status, content, reason string,
) (Run, error) {
	run, err := s.finalizeRun(ctx, u, runID, status, content, reason)
	if err == nil && run.Status != "running" && s.releaser != nil {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()

		_ = s.releaser.ReleaseRun(releaseCtx, runID) // recorded for retry by the releaser
	}

	return run, err
}

//nolint:gocognit // Chat publication and the run terminal write must remain visibly atomic.
func (s *Service) finalizeRun(
	ctx context.Context,
	u user.User,
	runID uuid.UUID,
	status, content, reason string,
) (Run, error) {
	if !terminal(status) || !utf8.ValidString(content) || strings.ContainsRune(content, 0) ||
		len(content) > maxContentBytes {
		return Run{}, ErrInvalidRequest
	}

	r, err := s.q.GetAgentRun(ctx, agentdb.GetAgentRunParams{ID: runID, UserID: u.ID})
	if err != nil {
		return Run{}, runLookupError(err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Run{}, err
	}

	defer func() { _ = tx.Rollback(ctx) }()

	current, err := s.chats.LockAgentPublicationTx(ctx, tx, u.ID, r.ChatID)
	if err != nil {
		return Run{}, err
	}

	q := s.q.WithTx(tx)

	r, err = q.GetAgentRunForUpdate(ctx, agentdb.GetAgentRunForUpdateParams{ID: runID, UserID: u.ID})
	if err != nil {
		return Run{}, runLookupError(err)
	}

	if r.Status != "running" {
		if err := tx.Commit(ctx); err != nil {
			return Run{}, err
		}

		return fromDB(r), nil
	}

	if current != r.GenerationID {
		status, content = "superseded", ""
	}

	publicationID := uuid.NewSHA1(r.ID, []byte("agent-publication:"+r.GenerationID.String()))

	if status != "superseded" {
		completionStatus := "provider_error"
		if status == "succeeded" {
			completionStatus = "complete"
		}

		if status == "cancelled" {
			completionStatus = "cancelled"
		}

		published, err := s.chats.PublishAgentResultTx(ctx, tx, r.ChatID, r.GenerationID, content, completionStatus)
		if err != nil {
			return Run{}, err
		}

		if !published {
			status, content = "superseded", ""
		}
	}

	terminal, _ := json.Marshal(struct {
		Outcome string `json:"outcome"`
		Content string `json:"content,omitempty"`
		Reason  string `json:"reason,omitempty"`
	}{status, content, reason})
	if len(terminal) > maxResultBytes {
		return Run{}, ErrInvalidRequest
	}

	if _, err := q.FinishAgentRun(ctx, agentdb.FinishAgentRunParams{
		ID: runID, Status: status, TerminalResult: terminal,
		PublicationID: uuid.NullUUID{UUID: publicationID, Valid: true},
	}); err != nil {
		return Run{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		committed, reconcileErr := s.q.GetAgentRun(ctx, agentdb.GetAgentRunParams{ID: runID, UserID: u.ID})
		if reconcileErr == nil && committed.Status == status && committed.PublicationID.Valid &&
			committed.PublicationID.UUID == publicationID {
			telemetry.RunFinished(status, reason, time.Since(r.CreatedAt))

			return fromDB(committed), nil
		}

		return Run{}, fmt.Errorf("%w: %w", ErrCommitUnconfirmed, err)
	}

	telemetry.RunFinished(status, reason, time.Since(r.CreatedAt))

	r.Status, r.TerminalResult, r.PublicationID = status, terminal, uuid.NullUUID{UUID: publicationID, Valid: true}

	return fromDB(r), nil
}

func (s *Service) reconcileStart(
	ctx context.Context,
	userID uuid.UUID,
	key string,
	fingerprint [32]byte,
	commitErr error,
) (Run, bool, error) {
	started, err := s.q.GetAgentStart(ctx, agentdb.GetAgentStartParams{UserID: userID, RequestKey: key})
	if err == nil && started.RunID.Valid && bytes.Equal(started.Fingerprint, fingerprint[:]) {
		run, err := s.q.GetAgentRun(ctx, agentdb.GetAgentRunParams{ID: started.RunID.UUID, UserID: userID})
		if err == nil {
			return fromDB(run), true, nil
		}
	}

	return Run{}, false, fmt.Errorf("%w: %w", ErrCommitUnconfirmed, commitErr)
}

func publicationID(run agentdb.AgentRun) uuid.UUID {
	return uuid.NewSHA1(run.ID, []byte("agent-publication:"+run.GenerationID.String()))
}

// Cancel records an idempotent cancellation terminal state for the owning User.
func (s *Service) Cancel(ctx context.Context, u user.User, runID uuid.UUID) (Run, error) {
	if _, err := s.Get(ctx, u, runID); err != nil {
		return Run{}, err
	}

	s.cancelExecution(runID)

	return s.Finalize(ctx, u, runID, "cancelled", "")
}

// Get returns a run only when its canonical User still owns the run and its Chat.
func (s *Service) Get(ctx context.Context, u user.User, runID uuid.UUID) (Run, error) {
	r, err := s.q.GetAgentRun(ctx, agentdb.GetAgentRunParams{ID: runID, UserID: u.ID})
	if err != nil {
		return Run{}, runLookupError(err)
	}

	return fromDB(r), nil
}

// ValidateExecution rejects a mismatched run/key/request before an HTTP stream commits headers.
func (s *Service) ValidateExecution(
	ctx context.Context,
	u user.User,
	runID uuid.UUID,
	key string,
	request []byte,
) (Run, error) {
	if !validKey(key) || len(request) > maxResultBytes {
		return Run{}, ErrInvalidRequest
	}

	run, err := s.Get(ctx, u, runID)
	if err != nil {
		return Run{}, err
	}

	start, err := s.q.GetAgentStart(ctx, agentdb.GetAgentStartParams{UserID: u.ID, RequestKey: key})
	if err != nil {
		return Run{}, runLookupError(err)
	}

	fingerprint := startFingerprint(run.ChatID, run.ConfigVersion, request)
	if !start.RunID.Valid || start.RunID.UUID != runID || !bytes.Equal(start.Fingerprint, fingerprint[:]) {
		return Run{}, ErrInvalidRequest
	}

	return run, nil
}

func validKey(key string) bool {
	if len(key) < 1 || len(key) > 255 {
		return false
	}

	for i := range key {
		if key[i] < '!' || key[i] > '~' {
			return false
		}
	}

	return true
}

func validConfig(v string) bool {
	return v != "" && len(v) <= 128 && utf8.ValidString(v) && !strings.ContainsRune(v, 0)
}

func terminal(v string) bool {
	return v == "succeeded" || v == "failed" || v == "budget_exhausted" || v == "cancelled" || v == "incomplete"
}

func validResultSize(r ai.InvocationResult) bool {
	size := len(r.RawStop) + len(r.Usage.Provider) + len(r.Usage.Raw)
	if r.Continuation != nil {
		size += len(r.Continuation.Provider) + len(r.Continuation.Version) + len(r.Continuation.Bytes)
	}

	for _, block := range r.Content {
		size += len(block.Text)
	}

	for _, call := range r.ToolCalls {
		if len(call.ID) > 255 || len(call.Name) > 128 || len(call.Arguments) > maxToolArgsBytes {
			return false
		}

		size += len(call.ID) + len(call.Name) + len(call.Arguments)
	}

	return size <= maxResultBytes && len(r.RawStop) <= 128 && len(r.Usage.Provider) <= 128 &&
		len(r.Usage.Raw) <= maxResultBytes && (len(r.Usage.Raw) == 0 || json.Valid(r.Usage.Raw)) &&
		(r.Continuation == nil || len(r.Continuation.Provider) <= 128 && len(r.Continuation.Version) <= 128 && len(r.Continuation.Bytes) <= maxResultBytes)
}

func validRequestSize(r ai.InvocationRequest) bool {
	size := 0
	for _, message := range r.Messages {
		size += len(message.Content)
		for _, call := range message.ToolCalls {
			size += len(call.ID) + len(call.Name) + len(call.Arguments)
		}

		if message.ToolResult != nil {
			size += len(message.ToolResult.CallID) + len(message.ToolResult.Value)
		}
	}

	for _, tool := range r.Tools {
		size += len(tool.Name) + len(tool.Description) + len(tool.Parameters)
	}

	if r.Continuation != nil {
		size += len(r.Continuation.Provider) + len(r.Continuation.Version) + len(r.Continuation.Bytes)
	}

	return size <= 1<<20
}

func sameJSON(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}

	decode := func(value []byte) ([]byte, error) {
		decoder := json.NewDecoder(bytes.NewReader(value))
		decoder.UseNumber()

		var parsed any
		if err := decoder.Decode(&parsed); err != nil {
			return nil, err
		}

		return json.Marshal(parsed)
	}

	x, errX := decode(a)
	y, errY := decode(b)

	return errX == nil && errY == nil && bytes.Equal(x, y)
}

func runLookupError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrRunNotFound
	}

	return err
}

func fromDB(r agentdb.AgentRun) Run {
	return Run{
		ID: r.ID, UserID: r.UserID, ProjectWorkspaceID: r.ProjectWorkspaceID, ChatID: r.ChatID,
		GenerationID: r.GenerationID, ConfigVersion: r.ConfigVersion, Status: r.Status,
		ExecutionClaimed: r.ExecutionClaimed,
		TerminalResult:   r.TerminalResult, PublicationID: r.PublicationID,
	}
}
