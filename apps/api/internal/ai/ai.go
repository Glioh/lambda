// Package ai is Lambda's provider-independent interface to AI models. Provider adapters
// live in subpackages (openai) and are the only code that speaks a provider's protocol.
package ai

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"time"
)

// Role is who wrote a Message in a model's input.
type Role string

// The roles a model accepts.
const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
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

// InvocationRequest is one complete, identity-bearing semantic model request.
// InvocationID remains stable across retries; AttemptID changes for each call.
type InvocationRequest struct {
	InvocationID string
	AttemptID    string
	Messages     []InvocationMessage
	Tools        []ToolDefinition
	// DisableParallelToolCalls asks the provider for at most one tool call per response.
	// Trusted dispatch still enforces execution policy if a provider ignores it.
	DisableParallelToolCalls bool `json:",omitempty"`
	MaxTokens                int
	Deadline                 time.Time
	Continuation             *Continuation
}

// InvocationMessage is a typed model input, including tool results paired by call ID.
type InvocationMessage struct {
	Role       Role
	Content    string
	ToolCalls  []ToolCall
	ToolResult *ToolResult
}

// ToolDefinition describes a tool without granting the model authority to execute it.
type ToolDefinition struct {
	Name        string
	Description string
	Parameters  json.RawMessage
}

// ToolCall is a complete provider call. Arguments must be one complete JSON value.
type ToolCall struct {
	ID        string
	Name      string
	Arguments json.RawMessage
}

// ToolResult pairs one local result to its originating provider call.
type ToolResult struct {
	CallID string
	Value  json.RawMessage
}

// StopReason is the normalized provider termination reason.
type StopReason string

// StopFinal and related values are normalized model stop reasons.
const (
	StopFinal      StopReason = "final"
	StopToolCalls  StopReason = "tool_calls"
	StopLength     StopReason = "length"
	StopRefusal    StopReason = "refusal"
	StopPaused     StopReason = "paused"
	StopCancelled  StopReason = "cancelled"
	StopFailed     StopReason = "failed"
	StopIncomplete StopReason = "incomplete"
	StopUnknown    StopReason = "unknown"
)

// UsageCertainty says whether usage is complete, provisional, or unavailable.
type UsageCertainty string

// UsageFinal and related values are provider usage confidence levels.
const (
	UsageFinal   UsageCertainty = "final"
	UsagePartial UsageCertainty = "partial"
	UsageUnknown UsageCertainty = "unknown"
)

// Usage is provider-reported metadata; unknown usage is never treated as zero.
type Usage struct {
	Certainty   UsageCertainty
	Input       int64
	Output      int64
	CachedInput *int64
	InputKnown  bool
	OutputKnown bool
	Provider    string
	Raw         json.RawMessage
}

// Continuation stores provider bytes opaquely. Callers must not interpret or replay them
// without an accepted provider contract.
type Continuation struct {
	Provider string
	Version  string
	Bytes    []byte
}

// InvocationResult is the complete semantic result of one attempt.
type InvocationResult struct {
	InvocationID string
	AttemptID    string
	Content      []ContentBlock
	ToolCalls    []ToolCall
	Stop         StopReason
	RawStop      string
	Usage        Usage
	Continuation *Continuation
	Err          error
	Cancelled    bool
}

// ContentBlock is an ordered text result block.
type ContentBlock struct {
	Text string
}

// InvocationModel produces one complete semantic result. It does not execute tools.
type InvocationModel interface {
	Invoke(ctx context.Context, request InvocationRequest) (InvocationResult, error)
}

// ContinuationRoute identifies an adapter's supported opaque continuation contract.
// Advertising a route does not authorize another provider, model or resume operation.
type ContinuationRoute struct{ Provider, Model, Version string }

// ContinuationModel is optional. Adapters without it cannot continue opaque state.
type ContinuationModel interface {
	InvocationModel
	ContinuationRoute() ContinuationRoute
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
