package durable

import (
	"context"
	"errors"
	"fmt"

	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/sdk/temporal"
)

// maxPayloadBytes bounds every encoded payload. Identifiers, epochs and outcome classes fit with
// room to spare; prompts, tool results and artifacts do not, so they fail instead of entering
// history that Chat deletion cannot erase.
const maxPayloadBytes = 2 << 10

// errPayloadTooLarge is returned when a workflow or activity tries to send content.
var errPayloadTooLarge = errors.New("durable payload exceeds the identifier-only limit")

type boundedCodec struct{}

func (boundedCodec) Encode(payloads []*commonpb.Payload) ([]*commonpb.Payload, error) {
	for _, p := range payloads {
		if size := len(p.GetData()); size > maxPayloadBytes {
			return nil, fmt.Errorf("%w: %d bytes", errPayloadTooLarge, size)
		}
	}

	return payloads, nil
}

func (boundedCodec) Decode(payloads []*commonpb.Payload) ([]*commonpb.Payload, error) {
	return payloads, nil
}

// Error classes recorded in history. Messages never carry wrapped error text, which may contain
// provider responses or identifiers that belong only in PostgreSQL.
const (
	ClassInternal   = "internal"
	ClassNotFound   = "not_found"
	ClassTerminal   = "terminal"
	ClassSuperseded = "superseded"
	ClassStaleEpoch = "stale_epoch"
	ClassInvalid    = "invalid"
	ClassBudget     = "budget"
	ClassUnknown    = "effect_unknown"
	ClassDenied     = "denied"
	ClassCancelled  = "cancelled"
	ClassRetryable  = "retryable"
)

// Classified carries a durable error class. Owner adapters wrap their errors with it; anything
// unclassified becomes ClassInternal and is retried under the activity's policy.
type Classified struct {
	Class     string
	Retryable bool
	cause     error
}

// Classify attaches a history-safe class to err.
func Classify(err error, class string, retryable bool) error {
	return &Classified{Class: class, Retryable: retryable, cause: err}
}

func (e *Classified) Error() string { return e.Class }

func (e *Classified) Unwrap() error { return e.cause }

// sanitize converts any activity error into an ApplicationError whose message and type are only a
// class, logging the class locally. Context cancellation is preserved so Temporal records it.
func sanitize(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}

	if errors.Is(err, context.Canceled) && ctx.Err() != nil {
		return temporal.NewCanceledError()
	}

	class, retryable := ClassInternal, true
	if c, ok := errors.AsType[*Classified](err); ok {
		class, retryable = c.Class, c.Retryable
	}

	if retryable {
		return temporal.NewApplicationError(class, class)
	}

	return temporal.NewNonRetryableApplicationError(class, class, nil)
}

// ErrorClass returns the durable class of an error returned by a workflow or activity future.
func ErrorClass(err error) string {
	if err == nil {
		return ""
	}

	if app, ok := errors.AsType[*temporal.ApplicationError](err); ok {
		return app.Type()
	}

	if _, ok := errors.AsType[*temporal.CanceledError](err); ok {
		return ClassCancelled
	}

	if _, ok := errors.AsType[*temporal.TimeoutError](err); ok {
		return "timeout"
	}

	return ClassInternal
}
