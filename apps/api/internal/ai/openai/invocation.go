package openai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openai/openai-go/v3/option"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/telemetry"
)

var _ ai.InvocationModel = (*Model)(nil)

const maxPreparedInvocationBytes = 256 << 10

// Invoke performs one bounded, non-retried semantic Chat Completions request. Merely
// implementing this interface does not wire a live model into the agent engineering route.
func (m *Model) Invoke(ctx context.Context, request ai.InvocationRequest) (ai.InvocationResult, error) {
	result := ai.InvocationResult{
		InvocationID: request.InvocationID,
		AttemptID:    request.AttemptID,
		Stop:         ai.StopFailed,
		Usage:        ai.Usage{Certainty: ai.UsageUnknown},
	}

	body, names, err := m.invocationBody(request)
	if err != nil {
		return invocationFailure(ctx, result, err)
	}

	deadline := minTime(request.Deadline, time.Now().Add(time.Minute))
	callCtx, cancel := context.WithDeadline(ctx, deadline)

	var response *http.Response

	defer func() {
		cancel()

		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
	}()

	started := time.Now()

	err = m.semantic.Execute(
		callCtx,
		http.MethodPost,
		"chat/completions",
		body,
		&response,
		option.WithMiddleware(func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
			res, err := next(req)
			if res != nil && res.StatusCode == http.StatusTooManyRequests {
				telemetry.Throttled()
			}

			if res != nil && res.Body != nil {
				res.Body = &boundedInvocationBody{
					Reader: io.LimitReader(res.Body, maxOpenAIStreamBytes+1),
					Closer: res.Body,
				}
			}

			return res, err
		}),
	)
	if err != nil || response == nil || response.StatusCode != http.StatusOK {
		return invocationFailure(callCtx, result, errors.New("semantic provider request failed"))
	}

	result, err = DecodeOpenAIStream(response.Body, request.InvocationID, request.AttemptID)
	telemetry.Logger(ctx).
		InfoContext(ctx, "Semantic provider invocation finished", "provider", "openai", "model", m.name, "latency_ms", time.Since(started).Milliseconds(), "provider_request_id", response.Header.Get("X-Request-ID"))

	if err != nil {
		return invocationFailure(callCtx, result, errors.New("semantic provider stream failed"))
	}

	for i := range result.ToolCalls {
		name, ok := names[result.ToolCalls[i].Name]
		if !ok {
			return invocationFailure(callCtx, result, errors.New("semantic provider returned an unknown tool"))
		}

		result.ToolCalls[i].Name = name
	}

	if ai.ValidateInvocation(request, result) != nil {
		return invocationFailure(callCtx, result, errors.New("invalid semantic provider result"))
	}

	if callCtx.Err() != nil {
		return invocationFailure(callCtx, result, callCtx.Err())
	}

	return result, nil
}

type boundedInvocationBody struct {
	io.Reader
	io.Closer
}

func invocationFailure(ctx context.Context, result ai.InvocationResult, cause error) (ai.InvocationResult, error) {
	result.ToolCalls = nil
	result.Stop = ai.StopFailed

	if ctx.Err() != nil {
		cause = ctx.Err()
		result.Cancelled = true
		result.Stop = ai.StopCancelled
	}

	result.Err = cause

	return result, cause
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}

	return b
}

// OpenAI function names cannot contain dots. Aliases never establish authority; only
// names in the exact request catalog map back, and collisions reject before I/O.
func providerToolName(name string) string {
	if len(name) <= 64 && name != "" && strings.IndexFunc(name, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '-'
	}) < 0 {
		return name
	}

	sum := sha256.Sum256([]byte(name))

	return "lambda_" + hex.EncodeToString(sum[:16])
}

func (m *Model) invocationBody(request ai.InvocationRequest) ([]byte, map[string]string, error) {
	invalid := errors.New("invalid semantic model request")
	if request.InvocationID == "" || request.AttemptID == "" || request.Deadline.IsZero() ||
		!request.Deadline.After(time.Now()) ||
		request.Continuation != nil ||
		request.MaxTokens < 1 ||
		request.MaxTokens > 4096 ||
		len(request.Messages) < 1 ||
		len(request.Messages) > 64 ||
		len(request.Tools) > 16 {
		return nil, nil, invalid
	}

	if err := boundedInvocationInput(request); err != nil {
		return nil, nil, invalid
	}

	if ai.ValidateInvocation(
		request,
		ai.InvocationResult{
			InvocationID: request.InvocationID,
			AttemptID:    request.AttemptID,
			Stop:         ai.StopFinal,
			Usage:        ai.Usage{Certainty: ai.UsageUnknown},
		},
	) != nil {
		return nil, nil, invalid
	}

	names := make(map[string]string, len(request.Tools))
	tools := make([]any, 0, len(request.Tools))
	for _, tool := range request.Tools {
		alias := providerToolName(tool.Name)
		if tool.Name == "" || len(tool.Name) > 128 || !utf8.ValidString(tool.Name) ||
			!utf8.ValidString(tool.Description) ||
			strings.ContainsRune(tool.Description, 0) ||
			!utf8.Valid(tool.Parameters) ||
			strings.ContainsRune(tool.Name, 0) ||
			names[alias] != "" ||
			!json.Valid(tool.Parameters) {
			return nil, nil, invalid
		}

		names[alias] = tool.Name
		tools = append(
			tools,
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        alias,
					"description": tool.Description,
					"parameters":  tool.Parameters,
				},
			},
		)
	}

	messages := make([]any, 0, len(request.Messages))
	for _, msg := range request.Messages {
		message := map[string]any{"role": msg.Role, "content": msg.Content}
		if msg.Role == ai.RoleTool {
			message["tool_call_id"] = msg.ToolResult.CallID
			message["content"] = string(msg.ToolResult.Value)
		}

		if len(msg.ToolCalls) > 0 {
			calls := make([]any, 0, len(msg.ToolCalls))
			for _, call := range msg.ToolCalls {
				calls = append(
					calls,
					map[string]any{
						"id":   call.ID,
						"type": "function",
						"function": map[string]any{
							"name":      providerToolName(call.Name),
							"arguments": string(call.Arguments),
						},
					},
				)
			}

			message["tool_calls"] = calls
		}

		messages = append(messages, message)
	}

	payload := map[string]any{
		"model":                 m.name,
		"messages":              messages,
		"stream":                true,
		"stream_options":        map[string]bool{"include_usage": true},
		"max_completion_tokens": request.MaxTokens,
	}
	if len(tools) > 0 {
		payload["tools"] = tools
	}

	if request.DisableParallelToolCalls {
		payload["parallel_tool_calls"] = false
	}

	body, err := json.Marshal(payload)
	if err != nil || len(body) > maxPreparedInvocationBytes {
		return nil, nil, invalid
	}

	return body, names, nil
}

func boundedInvocationInput(request ai.InvocationRequest) error {
	total := 0

	for _, message := range request.Messages {
		if !utf8.ValidString(message.Content) || strings.ContainsRune(message.Content, 0) ||
			len(message.ToolCalls) > 4 || message.ToolResult != nil && !utf8.Valid(message.ToolResult.Value) {
			return errors.New("invalid semantic message")
		}

		total += len(message.Content)
		for _, call := range message.ToolCalls {
			total += len(call.Arguments) + len(call.Name) + len(call.ID)
			if len(call.Arguments) > 64<<10 || !utf8.Valid(call.Arguments) || len(call.ID) > 256 ||
				!utf8.ValidString(call.ID) ||
				!utf8.ValidString(call.Name) {
				return errors.New("oversized semantic arguments")
			}
		}

		if message.ToolResult != nil {
			total += len(message.ToolResult.Value)
		}

		if total > maxPreparedInvocationBytes {
			return errors.New("oversized semantic messages")
		}
	}

	for _, tool := range request.Tools {
		total += len(tool.Name) + len(tool.Description) + len(tool.Parameters)
		if len(tool.Parameters) > 8<<10 || total > maxPreparedInvocationBytes {
			return errors.New("oversized semantic tools")
		}
	}

	return nil
}
