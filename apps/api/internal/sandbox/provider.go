// Package sandbox owns run-scoped, disposable execution environments: the Lambda-owned
// provider interface, the durable allocation record and the lifecycle policy (lazy create,
// ownership, caps, cancellation and teardown). No provider types leak through this package;
// internal/sandbox/e2b is the only adapter. Nothing here exposes a model-facing tool.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Metadata tag keys every sandbox carries so an allocation can be found without Lambda's
// database. The values are opaque identifiers, never secrets or prompt text.
const (
	TagRunID = "lambda_run_id"
	TagUser  = "lambda_user_id"
	TagEnv   = "lambda_env"
)

// Signal is a process signal Lambda may send.
type Signal string

// Supported signals.
const (
	SignalTerm Signal = "term"
	SignalKill Signal = "kill"
)

// ExecOutcome says how an Exec ended. Anything but OutcomeCompleted means the process did not
// finish on its own and was signalled; output is then partial and must not be treated as final.
type ExecOutcome string

// Exec outcomes.
const (
	OutcomeCompleted ExecOutcome = "completed"
	OutcomeTimeout   ExecOutcome = "timeout"
	OutcomeTooLarge  ExecOutcome = "too_large"
	OutcomeCancelled ExecOutcome = "cancelled"
	OutcomeStopped   ExecOutcome = "stopped"
)

// CreateSpec is a provider-neutral request for one sandbox.
type CreateSpec struct {
	TemplateID     string
	CPUCount       int
	MemoryMB       int
	Timeout        time.Duration
	Tags           map[string]string
	IdempotencyKey string
}

// Instance is a created sandbox. It carries no credential: adapters keep any per-sandbox
// access token in memory.
type Instance struct {
	ID         string
	TemplateID string
	CPUCount   int
	MemoryMB   int
	ExpiresAt  time.Time
}

// Info is the provider's current view of a sandbox.
type Info struct {
	ID         string
	TemplateID string
	Running    bool
	Tags       map[string]string
	ExpiresAt  time.Time
	CPUCount   int
	MemoryMB   int
	// Restricted reports the provider's own confirmation of the accepted profile (deny-all
	// egress, no public inbound traffic, kill on timeout). ProfileReported is false when the
	// provider did not report it, in which case it is unverified, not safe.
	Restricted      bool
	ProfileReported bool
}

// OutputStream names a process output stream.
type OutputStream string

// Output streams.
const (
	Stdout OutputStream = "stdout"
	Stderr OutputStream = "stderr"
)

// ExecSpec is one command run. Tag is unique per exec and lets the caller signal the process
// before the provider has reported its pid.
type ExecSpec struct {
	Tag            string
	Command        string
	Timeout        time.Duration
	MaxOutputBytes int
	// OnOutput, when set, receives each accepted chunk in order. It must not retain the slice.
	OnOutput func(OutputStream, []byte)
	// Exchange handles bounded output chunks and optionally replies on stdin. The callback
	// must honor ctx; an error aborts execution. Replies share MaxOutputBytes as an input cap.
	Exchange func(context.Context, OutputStream, []byte) ([]byte, error)
}

// ExecResult is the bounded result of one command. Stdout and Stderr together never exceed
// ExecSpec.MaxOutputBytes. When Outcome is OutcomeTooLarge the kept bytes are a prefix: output
// was cut, never silently.
type ExecResult struct {
	Outcome    ExecOutcome
	ExitCode   int
	Stdout     []byte
	Stderr     []byte
	Duration   time.Duration
	KillFailed bool
}

// Provider is the Lambda-owned boundary to a sandbox vendor. Implementations must be safe for
// concurrent use, bound every call, and never put credentials in returned errors.
type Provider interface {
	// Name identifies the provider in allocation records.
	Name() string
	// Create starts one sandbox. An error that is not Definite means it may exist.
	Create(ctx context.Context, spec CreateSpec) (Instance, error)
	// Exec streams a command with a hard output cap. On timeout, cap or cancellation it
	// signals the process before returning and reports the outcome; it never leaves the
	// process running knowingly (KillFailed says when it could not confirm that).
	Exec(ctx context.Context, id string, spec ExecSpec) (ExecResult, error)
	Inspect(ctx context.Context, id string) (Info, error)
	// Signal sends a signal to the process started with the given exec tag.
	Signal(ctx context.Context, id, execTag string, sig Signal) error
	// Destroy removes the sandbox. A sandbox that is already gone is success.
	Destroy(ctx context.Context, id string) error
	// List returns sandboxes whose tags contain every given pair.
	List(ctx context.Context, tags map[string]string) ([]Info, error)
}

// ErrNotFound reports a sandbox the provider no longer has.
var ErrNotFound = errors.New("sandbox not found")

// ProviderError is a provider failure reduced to a class. It never carries response bodies,
// URLs or credentials.
type ProviderError struct {
	Op     string
	Class  string
	Status int
	// Definite is true when the provider refused the request, so nothing was created.
	Definite bool
}

func (e *ProviderError) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("sandbox provider %s failed: %s (HTTP %d)", e.Op, e.Class, e.Status)
	}

	return fmt.Sprintf("sandbox provider %s failed: %s", e.Op, e.Class)
}

// Is lets errors.Is(err, ErrNotFound) match a not_found provider error.
func (e *ProviderError) Is(target error) bool {
	return target == ErrNotFound && e.Class == "not_found"
}

// ErrorClass returns a short, secret-free class for an error, suitable for records and logs.
func ErrorClass(err error) string {
	var pe *ProviderError

	switch {
	case err == nil:
		return ""
	case errors.As(err, &pe):
		return pe.Class
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	default:
		return "internal"
	}
}
