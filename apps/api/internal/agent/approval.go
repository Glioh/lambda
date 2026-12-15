package agent

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Glioh/lambda/apps/api/internal/agent/internal/agentdb"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/telemetry"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// Approval-gated writes (AH7.3). A write-effect tool exists only in the durable write
// configuration and only when a write backend is registered; production registers none. Before
// any write, the owner must approve the exact call (tool version and canonical argument digest).
// The approval is consumed once, under the run fence, immediately before dispatch through the
// shared DispatchTool boundary; denial and expiry become explicit tool results.

const (
	// WriteConfig is the durable configuration that exposes the approval-gated mock write tool.
	WriteConfig    = "mock-write-v1"
	writeToolName  = "mock.v1.write"
	writeSchema    = `{"type":"object","properties":{"title":{"type":"string"}},"required":["title"],"additionalProperties":false}`
	writeOutputMax = 1024
	approvalTTL    = 5 * time.Minute
)

var (
	// ErrApprovalUnavailable rejects a decision on a missing, decided, expired or foreign approval.
	ErrApprovalUnavailable = errors.New("agent approval is not pending")
	// ErrApprovalMismatch rejects a decision whose echoed digest differs from the pending call.
	ErrApprovalMismatch = errors.New("agent approval digest mismatch")
)

// WriteBackend performs one external write. Key is the stable tool execution identity; a
// backend must return the original result when it sees the same key again (remote idempotency).
type WriteBackend interface {
	Write(ctx context.Context, key, userID uuid.UUID, arguments json.RawMessage) (json.RawMessage, error)
}

// SetWriteBackend registers the only external-write backend. Call before serving requests.
func (s *Service) SetWriteBackend(b WriteBackend) { s.writeBackend = b }

func writeDescriptor() toolDescriptor {
	return toolDescriptor{
		Name: writeToolName, Version: "1", Description: "Create one ticket in the mock tracker after owner approval.",
		InputSchema: json.RawMessage(writeSchema), OutputContract: "Created ticket identifier JSON.",
		SchemaDigest: schemaDigest(json.RawMessage(writeSchema)),
		Backend:      "native_write", Capability: "mock.write", Effect: "external_write", RetryClass: "idempotent",
		TimeoutMillis: 1000, MaxInputBytes: 1024, MaxOutputBytes: writeOutputMax,
	}
}

func authorizedWriteDescriptor(tool toolDescriptor, inputBytes int) bool {
	want := writeDescriptor()

	return tool.Name == want.Name && tool.Version == want.Version && tool.Backend == want.Backend &&
		tool.Capability == want.Capability && tool.Effect == want.Effect && tool.RetryClass == want.RetryClass &&
		tool.SchemaDigest == want.SchemaDigest && tool.TimeoutMillis == want.TimeoutMillis &&
		tool.MaxInputBytes == want.MaxInputBytes && inputBytes <= want.MaxInputBytes &&
		tool.MaxOutputBytes == want.MaxOutputBytes && tool.OutputContract == want.OutputContract
}

type approvalGrantKey struct{}

// approvalGrant is the trusted, request-local permission for one exact write call.
type approvalGrant struct {
	invocationID uuid.UUID
	callID       string
	digest       string
	denied       string
}

func validateWriteOutput(value []byte) error {
	var out struct {
		ID       string `json:"id,omitempty"`
		Approval string `json:"approval,omitempty"`
	}

	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.DisallowUnknownFields()

	if decoder.Decode(&out) != nil || (out.ID == "") == (out.Approval == "") || len(out.ID) > 128 ||
		(out.Approval != "" && out.Approval != "denied" && out.Approval != "expired") {
		return ErrInvalidRequest
	}

	return nil
}

// approvedWrite is the native_write backend. It runs only with a grant for this exact call; a
// denied grant returns the explicit denial result without contacting the backend.
func (s *Service) approvedWrite(
	ctx context.Context, scope runScope, invocationID uuid.UUID, call ai.ToolCall, executionID uuid.UUID,
) (json.RawMessage, error) {
	grant, ok := ctx.Value(approvalGrantKey{}).(approvalGrant)
	if !ok || s.writeBackend == nil {
		return nil, ErrInvalidRequest
	}

	digest, err := canonicalToolArgumentDigest(call)
	if err != nil || grant.invocationID != invocationID || grant.callID != call.ID || grant.digest != digest {
		return nil, ErrIdentityMismatch
	}

	if grant.denied != "" {
		return json.Marshal(struct {
			Approval string `json:"approval"`
		}{grant.denied})
	}

	return s.writeBackend.Write(ctx, executionID, scope.userID, call.Arguments)
}

// Approval is the owner-visible description of one gated call.
type Approval struct {
	ID             uuid.UUID
	ToolName       string
	ToolVersion    string
	ArgumentDigest string
	Action         string
	Target         string
	Impact         string
	State          string
	ExpiresAt      time.Time
}

func publicApproval(a agentdb.AgentApproval) Approval {
	return Approval{
		ID:             a.ID,
		ToolName:       a.ToolName,
		ToolVersion:    a.ToolVersion,
		ArgumentDigest: hex.EncodeToString(a.ArgumentDigest),
		Action:         a.Action,
		Target:         a.Target,
		Impact:         a.Impact,
		State:          a.State,
		ExpiresAt:      a.ExpiresAt,
	}
}

// ListApprovals returns a run's approvals to its owner.
func (s *Service) ListApprovals(ctx context.Context, u user.User, runID uuid.UUID) ([]Approval, error) {
	if _, err := s.Get(ctx, u, runID); err != nil {
		return nil, err
	}

	rows, err := s.q.ListAgentApprovals(ctx, runID)
	if err != nil {
		return nil, err
	}

	out := make([]Approval, 0, len(rows))
	for _, r := range rows {
		out = append(out, publicApproval(r))
	}

	return out, nil
}

// DecideApproval records the owner's decision on a pending approval. The caller echoes the
// argument digest it displayed, so a decision can never apply to different arguments.
func (s *Service) DecideApproval(
	ctx context.Context, u user.User, runID, approvalID uuid.UUID, approve bool, digest string,
) (Approval, error) {
	run, err := s.Get(ctx, u, runID)
	if err != nil {
		return Approval{}, err
	}

	if run.Status != "running" {
		return Approval{}, ErrRunTerminal
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Approval{}, err
	}

	defer func() { _ = tx.Rollback(ctx) }()

	q := s.q.WithTx(tx)

	a, err := q.GetAgentApprovalForUpdate(ctx, agentdb.GetAgentApprovalForUpdateParams{ID: approvalID, RunID: runID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Approval{}, ErrApprovalUnavailable
		}

		return Approval{}, err
	}

	if hex.EncodeToString(a.ArgumentDigest) != digest {
		return Approval{}, ErrApprovalMismatch
	}

	state := "denied"
	if approve {
		state = "approved"
	}

	n, err := q.DecideAgentApproval(ctx, agentdb.DecideAgentApprovalParams{
		ID: approvalID, State: state, DecidedBy: uuid.NullUUID{UUID: u.ID, Valid: true},
	})
	if err != nil {
		return Approval{}, err
	}

	if n == 0 {
		return Approval{}, ErrApprovalUnavailable
	}

	if err := tx.Commit(ctx); err != nil {
		return Approval{}, fmt.Errorf("%w: %w", ErrCommitUnconfirmed, err)
	}

	telemetry.Approval(approve)

	a.State = state

	return publicApproval(a), nil
}

// gateWrite resolves the approval for one gated call. It returns a context carrying the grant
// when the call may be dispatched (approved or explicitly denied/expired), or the expiry to wait
// for while the approval is pending.
func (s *Service) gateWrite(
	ctx context.Context, d durableRun, invocationID uuid.UUID, call ai.ToolCall,
) (context.Context, time.Time, error) {
	digest, err := canonicalToolArgumentDigest(call)
	if err != nil {
		return nil, time.Time{}, err
	}

	digestBytes, _ := hex.DecodeString(digest)
	tool := writeDescriptor()

	a, err := s.q.GetAgentApprovalForCall(ctx, agentdb.GetAgentApprovalForCallParams{
		RunID: d.run.ID, InvocationID: invocationID, ProviderCallID: call.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		expires := time.Now().Add(approvalTTL)
		if limit := d.durable.Deadline.Add(-30 * time.Second); limit.Before(expires) {
			expires = limit
		}

		var args struct {
			Title string `json:"title"`
		}

		_ = json.Unmarshal(call.Arguments, &args)

		if _, err := s.q.CreateAgentApproval(ctx, agentdb.CreateAgentApprovalParams{
			RunID:          d.run.ID,
			InvocationID:   invocationID,
			ProviderCallID: call.ID,
			ToolName:       tool.Name,
			ToolVersion:    tool.Version,
			ArgumentDigest: digestBytes,
			Action:         "Create one ticket",
			Target:         "Mock tracker",
			Impact:         "Creates a ticket titled " + quoteBounded(args.Title),
			ExpiresAt:      expires,
		}); err != nil {
			return nil, time.Time{}, err
		}

		return nil, expires, nil
	}

	if err != nil {
		return nil, time.Time{}, err
	}

	if a.ToolVersion != tool.Version || !bytes.Equal(a.ArgumentDigest, digestBytes) {
		return nil, time.Time{}, ErrIdentityMismatch
	}

	grant := approvalGrant{invocationID: invocationID, callID: call.ID, digest: digest}

	switch a.State {
	case "pending":
		if time.Now().Before(a.ExpiresAt) {
			return nil, a.ExpiresAt, nil
		}

		if _, err := s.q.ExpireAgentApproval(ctx, a.ID); err != nil {
			return nil, time.Time{}, err
		}

		grant.denied = "expired"
	case "expired":
		grant.denied = "expired"
	case "denied":
		grant.denied = "denied"
	case "approved":
		if err := s.consumeApproval(ctx, d, a.ID); err != nil {
			return nil, time.Time{}, err
		}
	case "consumed":
		// A retry after consumption re-dispatches under the same execution key; the backend is
		// idempotent on that key, and a completed result replays before any backend call.
	default:
		return nil, time.Time{}, ErrInvalidRequest
	}

	return context.WithValue(ctx, approvalGrantKey{}, grant), time.Time{}, nil
}

func (s *Service) consumeApproval(ctx context.Context, d durableRun, approvalID uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}

	defer func() { _ = tx.Rollback(ctx) }()

	current, err := s.chats.LockAgentPublicationTx(ctx, tx, d.run.UserID, d.run.ChatID)
	if err != nil {
		return err
	}

	q := s.q.WithTx(tx)

	run, err := q.GetAgentRunForUpdate(ctx, agentdb.GetAgentRunForUpdateParams{ID: d.run.ID, UserID: d.run.UserID})
	if err != nil {
		return runLookupError(err)
	}

	if err := executableRun(run, current, d.scope); err != nil {
		return err
	}

	locked, err := q.GetAgentDurableRunForUpdate(ctx, d.run.ID)
	if err != nil {
		return err
	}

	if locked.Epoch != d.durable.Epoch {
		return ErrDurableEpoch
	}

	if _, err := q.ConsumeAgentApproval(ctx, approvalID); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("%w: %w", ErrCommitUnconfirmed, err)
	}

	return nil
}

// parseWriteTitle accepts exactly {"title": <1-120 characters of printable UTF-8>}.
func parseWriteTitle(arguments []byte) (string, error) {
	var args struct {
		Title *string `json:"title"`
	}

	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.DisallowUnknownFields()

	if decoder.Decode(&args) != nil || decoder.More() || args.Title == nil {
		return "", ErrInvalidRequest
	}

	title := *args.Title
	if n := utf8.RuneCountInString(title); n < 1 || n > 120 || !utf8Text(title) ||
		strings.ContainsFunc(title, unicode.IsControl) {
		return "", ErrInvalidRequest
	}

	return title, nil
}

func quoteBounded(s string) string {
	if len(s) > 120 {
		s = s[:120]
	}

	b, _ := json.Marshal(s)

	return string(b)
}
