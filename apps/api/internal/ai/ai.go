// Package ai is Lambda's provider-independent interface to AI models. Provider adapters
// live in subpackages (openai) and are the only code that speaks a provider's protocol.
package ai

import (
	"context"
	"errors"
	"iter"
)

// Role is who wrote a Message in a model's input.
type Role string

// The roles a model accepts.
const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Message is one turn of a model's input.
type Message struct {
	Role    Role
	Content string
	// Images contains model-only data URLs, never public read capabilities.
	Images []string
}

// Request is the input for one response.
type Request struct {
	Messages []Message
	// MaxTokens caps the response's length in tokens; zero leaves it to the model.
	MaxTokens int
}

// ErrIncomplete reports that the provider's stream ended before the response finished,
// for example because the connection dropped. The tokens yielded so far are a partial
// response.
var ErrIncomplete = errors.New("AI response stream ended before the response finished")

// Model generates responses from one AI model. Chat completions and title generation
// both use it; each holds its own Model.
type Model interface {
	// Stream sends request and yields the response's text in order, one provider chunk
	// at a time. The request starts when iteration starts. Iteration ends after the last
	// chunk, or with a single non-nil error as the final pair.
	//
	// Breaking out of the loop or ending ctx aborts the upstream request. When ctx ends,
	// the error wraps ctx.Err(), so errors.Is with context.Canceled or
	// context.DeadlineExceeded tells a cancellation or a timeout from a provider failure.
	Stream(ctx context.Context, request Request) iter.Seq2[string, error]
}
