package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Glioh/lambda/apps/api/internal/agent/internal/agentdb"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
)

// Durable Code Mode (ADR 0017 amendment 2026-12-12). A Code Mode call runs in its own versioned
// activity. Its inputs are recorded before any sandbox work: the code and bootstrap digests, the
// runtime, a PRNG seed and a frozen clock, which the determinism prelude pins in the guest. A
// worker crash then converges on one of three outcomes:
//   - the result committed: replay, no second execution;
//   - no sandbox was ever allocated for the run: no guest ran, so the call is retried once under
//     the recorded seed and clock (classified safe retry);
//   - a sandbox was allocated: the guest may have run and its one sandbox per run is spent, so
//     the sandbox is destroyed and the run ends incomplete/code_effect_unknown.
// The sandbox is released after every execution, before classification and when the workflow
// closes; the sandbox sweep remains the backstop for exhausted release retries.

const codeToolName = "codemode"

//go:embed code_determinism.cjs
var codeDeterminismPrelude string

type codeDeterminismKey struct{}

// codeDeterminism carries the recorded guest inputs of one durable Code Mode call.
type codeDeterminism struct {
	seed  int64
	clock int64
}

// durableCodeBootstrapDigest identifies the guest program around the user code: a recorded call
// re-executes only under the identical prelude, bootstrap and runtime.
func durableCodeBootstrapDigest() [32]byte {
	return sha256.Sum256([]byte(codeRuntime + "\x00" + codeDeterminismPrelude + "\x00" + codeBootstrap))
}

// CodeDurable executes the pending Code Mode call of committed step `step`, or replays it. Calls
// before it in the step must already be dispatched; the dispatch activity continues after it.
func (s *Service) CodeDurable(ctx context.Context, runID uuid.UUID, epoch int64, step int16) (DurableStep, error) {
	return s.dispatchDurableStep(ctx, runID, epoch, step, true)
}

// ReleaseDurable destroys the sandbox of a terminal run. A run still running keeps its sandbox:
// a stale workflow execution must never tear down the current execution's sandbox.
func (s *Service) ReleaseDurable(ctx context.Context, runID uuid.UUID) error {
	if s.codeSandbox == nil {
		return nil
	}

	run, err := s.q.GetAgentRunByID(ctx, runID)
	if errors.Is(err, pgx.ErrNoRows) {
		// The Chat was deleted; the allocation row (no foreign key) still names the sandbox.
		return s.codeSandbox.ReleaseRun(ctx, runID)
	}

	if err != nil {
		return err
	}

	if run.Status == "running" {
		return nil
	}

	return s.codeSandbox.ReleaseRun(ctx, runID)
}

func (s *Service) pendingCode(ctx context.Context, runID, invocationID uuid.UUID, call ai.ToolCall) (bool, error) {
	if call.Name != codeToolName {
		return false, nil
	}

	execution, err := s.q.GetAgentToolExecutionState(ctx, agentdb.GetAgentToolExecutionStateParams{
		RunID: runID, InvocationID: invocationID, ProviderCallID: call.ID, ToolName: codeToolName,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}

	if err != nil {
		return false, err
	}

	return execution.State != "completed", nil
}

func (s *Service) runDurableCode(
	ctx context.Context, d durableRun, record durableStepRecord, request ai.InvocationRequest,
	call ai.ToolCall, seen map[string]bool, eventBytes int,
) (DurableStep, error) {
	code, err := parseCode(call.Arguments)
	if err != nil || s.codeSandbox == nil {
		// The trusted boundary refuses it definitively; nothing reaches a sandbox.
		out, _, err := s.dispatchDurableCall(ctx, d, record, request, call, seen, eventBytes)
		return out, err
	}

	key := agentdb.GetAgentDurableCodeParams{
		RunID:          d.run.ID,
		InvocationID:   record.invocationID,
		ProviderCallID: call.ID,
	}

	created, err := s.beginDurableCode(ctx, d, key, code)
	if err != nil {
		return DurableStep{}, err
	}

	row, err := s.q.GetAgentDurableCode(ctx, key)
	if err != nil {
		return DurableStep{}, err
	}

	switch row.State {
	case "completed":
		// Recorded complete but the tool result is missing: the journal is inconsistent.
		return DurableStep{}, ErrIdentityMismatch
	case "failed", "unknown":
		return s.durableTerminal(ctx, d, "incomplete", "code_effect_unknown")
	}

	if !created {
		retry, err := s.classifyInterruptedCode(ctx, d, key, row)
		if err != nil || !retry {
			if err == nil {
				return s.durableTerminal(ctx, d, "incomplete", "code_effect_unknown")
			}

			return DurableStep{}, err
		}
	}

	attempt := row.Attempts
	if !created {
		attempt++
	}

	if err := s.admitDurableCode(ctx, d, key, attempt); err != nil {
		return s.refuseDurableCode(ctx, d, key, err)
	}

	pinned := context.WithValue(ctx, codeDeterminismKey{}, codeDeterminism{seed: row.Seed, clock: row.ClockMs})

	out, _, err := s.dispatchDurableCall(pinned, d, record, request, call, seen, eventBytes)
	if err != nil {
		// Worker loss or a transient error: the row stays started for the next attempt.
		return DurableStep{}, err
	}

	state := "completed"
	if out.Terminal {
		state = "failed"
	}

	allocation := uuid.NullUUID{}
	if a, err := s.codeSandbox.Allocation(ctx, d.run.ID); err == nil {
		allocation = uuid.NullUUID{UUID: a.ID, Valid: true}
	}

	if err := s.q.FinishAgentDurableCode(ctx, agentdb.FinishAgentDurableCodeParams{
		RunID: key.RunID, InvocationID: key.InvocationID, ProviderCallID: key.ProviderCallID,
		State: state, SandboxAllocationID: allocation,
	}); err != nil && !out.Terminal {
		return DurableStep{}, err
	}

	return out, nil
}

// beginDurableCode records the call's guest inputs under the durable row lock. It reports
// whether this attempt created the record; false means an earlier attempt began the call.
func (s *Service) beginDurableCode(
	ctx context.Context, d durableRun, key agentdb.GetAgentDurableCodeParams, code string,
) (bool, error) {
	var seed [4]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return false, err
	}

	codeDigest := sha256.Sum256([]byte(code))
	bootstrap := durableCodeBootstrapDigest()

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

	n, err := q.CreateAgentDurableCode(ctx, agentdb.CreateAgentDurableCodeParams{
		RunID: key.RunID, InvocationID: key.InvocationID, ProviderCallID: key.ProviderCallID,
		Epoch: locked.Epoch, CodeSha256: codeDigest[:], BootstrapSha256: bootstrap[:], Runtime: codeRuntime,
		Seed: int64(binary.BigEndian.Uint32(seed[:])), ClockMs: time.Now().UnixMilli(),
	})
	if err != nil {
		return false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("%w: %w", ErrCommitUnconfirmed, err)
	}

	return n == 1, nil
}

// classifyInterruptedCode handles a call an earlier attempt began. It first destroys any sandbox
// the earlier attempt left (killing a zombie guest), then allows one retry only when no sandbox
// was ever allocated for the run and the guest program is unchanged.
func (s *Service) classifyInterruptedCode(
	ctx context.Context, d durableRun, key agentdb.GetAgentDurableCodeParams, row agentdb.AgentDurableCodeExecution,
) (bool, error) {
	if err := s.codeSandbox.ReleaseRun(ctx, d.run.ID); err != nil {
		return false, err
	}

	allocation, err := s.codeSandbox.Allocation(ctx, d.run.ID)
	if err == nil {
		return false, s.q.FinishAgentDurableCode(ctx, agentdb.FinishAgentDurableCodeParams{
			RunID: key.RunID, InvocationID: key.InvocationID, ProviderCallID: key.ProviderCallID,
			State: "unknown", SandboxAllocationID: uuid.NullUUID{UUID: allocation.ID, Valid: true},
		})
	}

	if !errors.Is(err, sandbox.ErrSandboxUnavailable) {
		return false, err
	}

	bootstrap := durableCodeBootstrapDigest()
	if row.Runtime != codeRuntime || string(row.BootstrapSha256) != string(bootstrap[:]) {
		return false, s.q.FinishAgentDurableCode(ctx, agentdb.FinishAgentDurableCodeParams{
			RunID: key.RunID, InvocationID: key.InvocationID, ProviderCallID: key.ProviderCallID, State: "unknown",
		})
	}

	return s.retryDurableCode(ctx, d, key)
}

// retryDurableCode spends the call's one retry and removes a result-less reservation an
// earlier attempt left, in one transaction under the durable row lock.
func (s *Service) retryDurableCode(
	ctx context.Context,
	d durableRun,
	key agentdb.GetAgentDurableCodeParams,
) (bool, error) {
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

	n, err := q.RetryAgentDurableCode(ctx, agentdb.RetryAgentDurableCodeParams{
		RunID: key.RunID, InvocationID: key.InvocationID, ProviderCallID: key.ProviderCallID, Epoch: locked.Epoch,
	})
	if err != nil {
		return false, err
	}

	if n == 0 {
		if err := q.FinishAgentDurableCode(ctx, agentdb.FinishAgentDurableCodeParams{
			RunID: key.RunID, InvocationID: key.InvocationID, ProviderCallID: key.ProviderCallID, State: "unknown",
		}); err != nil {
			return false, err
		}

		return false, tx.Commit(ctx)
	}

	execution, err := q.GetAgentToolExecutionState(ctx, agentdb.GetAgentToolExecutionStateParams{
		RunID: key.RunID, InvocationID: key.InvocationID, ProviderCallID: key.ProviderCallID, ToolName: codeToolName,
	})
	if err == nil && execution.State == "reserved" {
		if _, err := q.DeleteReservedAgentToolExecution(ctx, agentdb.DeleteReservedAgentToolExecutionParams{
			RunID: key.RunID, InvocationID: key.InvocationID, ProviderCallID: key.ProviderCallID,
			ExecutionID: execution.ExecutionID,
		}); err != nil {
			return false, err
		}
	} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("%w: %w", ErrCommitUnconfirmed, err)
	}

	return true, nil
}

// refuseDurableCode ends a Code Mode call whose sandbox time the hold cannot cover; other
// admission errors are returned for a retry.
func (s *Service) refuseDurableCode(
	ctx context.Context, d durableRun, key agentdb.GetAgentDurableCodeParams, err error,
) (DurableStep, error) {
	if !errors.Is(err, errBillingRefused) {
		return DurableStep{}, err
	}

	if err := s.q.FinishAgentDurableCode(ctx, agentdb.FinishAgentDurableCodeParams{
		RunID: key.RunID, InvocationID: key.InvocationID, ProviderCallID: key.ProviderCallID, State: "failed",
	}); err != nil {
		return DurableStep{}, err
	}

	return s.durableTerminal(ctx, d, "budget_exhausted", "billing")
}
