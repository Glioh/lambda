package sandbox

import (
	"context"
	"errors"
)

// Agent run outcomes a sandbox failure maps to. The statuses are the existing agent run
// statuses and the reasons follow the run reason vocabulary (cancelled and deadline already
// exist; sandbox_lost is the incomplete outcome ADR 0015 names).
const (
	StatusCancelled  = "cancelled"
	StatusFailed     = "failed"
	StatusIncomplete = "incomplete"

	ReasonCancelled      = "cancelled"
	ReasonDeadline       = "deadline"
	ReasonSandboxLost    = "sandbox_lost"
	ReasonSandboxCleanup = "sandbox_cleanup_failed"
	ReasonSandboxUnready = "sandbox_unavailable"
)

// RunOutcome maps the error of Exec to the terminal status and reason a caller should finalize a
// still-running agent run with. ok is false when err is nil or does not end the run (an invalid
// request, a full concurrency cap or a command that simply exited non-zero is the caller's to
// handle). It never maps to a success: a lost, expired, cancelled or uncleaned sandbox is
// reported as such, and Lambda does not resume processes or snapshots. Recovery is limited to
// the caller starting a new run from committed inputs and the pinned template.
//
// A failed destroy takes the lowest precedence only when nothing else explains the end, because
// the original cause is the truthful outcome; the pending cleanup stays recorded and retried.
func RunOutcome(err error) (status, reason string, ok bool) {
	switch {
	case err == nil:
		return "", "", false
	case errors.Is(err, context.Canceled):
		return StatusCancelled, ReasonCancelled, true
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, ErrBudgetExhausted):
		return StatusFailed, ReasonDeadline, true
	case errors.Is(err, ErrSandboxLost), errors.Is(err, ErrSandboxExpired):
		return StatusIncomplete, ReasonSandboxLost, true
	case errors.Is(err, ErrDestroyFailed):
		return StatusIncomplete, ReasonSandboxCleanup, true
	case errors.Is(err, ErrSandboxUnavailable):
		return StatusIncomplete, ReasonSandboxUnready, true
	default:
		return "", "", false
	}
}
