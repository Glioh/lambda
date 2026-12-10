package openai

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/Glioh/lambda/apps/api/internal/ai"
)

type openAIUsage struct {
	Prompt     *int64 `json:"prompt_tokens"`
	Completion *int64 `json:"completion_tokens"`
	Details    *struct {
		Cached *int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

const maxOpenAIStreamBytes = 8 << 20

// DecodeOpenAIStream normalizes a complete OpenAI Chat Completions SSE stream. It is
// shared by offline fixtures and the opt-in semantic invocation transport.
//
//nolint:gocognit // Ordered deltas must be assembled in one pass to preserve stream identity.
func DecodeOpenAIStream(reader io.Reader, invocationID, attemptID string) (ai.InvocationResult, error) {
	result := ai.InvocationResult{
		InvocationID: invocationID,
		AttemptID:    attemptID,
		Usage:        ai.Usage{Certainty: ai.UsageUnknown},
	}

	stream, err := io.ReadAll(io.LimitReader(reader, maxOpenAIStreamBytes+1))
	if err != nil {
		return failedOpenAIInvocation(result, "read OpenAI stream", err)
	}

	if len(stream) > maxOpenAIStreamBytes {
		return failedOpenAIInvocation(result, "OpenAI stream exceeds size limit", nil)
	}

	type call struct {
		id, name string
		args     strings.Builder
	}

	calls := map[int]*call{}

	var (
		finish                  string
		usageInput, usageOutput *int64
	)

	usageConflict := false

	var usageEvidence json.RawMessage

	seenDone := false
	responseBytes, callCount, contentCount := 0, 0, 0
	scanner := bufio.NewScanner(bytes.NewReader(stream))
	scanner.Buffer(make([]byte, 4096), 1<<20)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") || !strings.HasPrefix(line, "data:") {
			continue
		}

		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			if seenDone {
				return failedOpenAIInvocation(result, "duplicate OpenAI stream terminator", nil)
			}

			seenDone = true

			continue
		}

		if seenDone {
			return failedOpenAIInvocation(result, "OpenAI event after stream terminator", nil)
		}

		var event struct {
			Choices []struct {
				Index *int `json:"index"`
				Delta struct {
					Content   string `json:"content"`
					Refusal   string `json:"refusal"`
					ToolCalls []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Type     string `json:"type"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
					FunctionCall json.RawMessage `json:"function_call"`
				} `json:"delta"`
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
			Usage *openAIUsage `json:"usage"`
		}
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			return failedOpenAIInvocation(result, "malformed OpenAI stream event", err)
		}

		if len(event.Choices) > 1 ||
			(len(event.Choices) == 1 && (event.Choices[0].Index == nil || *event.Choices[0].Index != 0)) {
			return failedOpenAIInvocation(result, "unsupported OpenAI choice index/count", nil)
		}

		if event.Usage != nil {
			usageEvidence = appendOpenAIUsageEvidence(usageEvidence, data)
			if err := recordOpenAIUsage(
				&result,
				event.Usage,
				&usageInput,
				&usageOutput,
				&usageConflict,
				usageEvidence,
			); err != nil {
				return failedOpenAIInvocation(result, "invalid OpenAI usage", err)
			}
		}

		if finish != "" && len(event.Choices) != 0 {
			return failedOpenAIInvocation(result, "OpenAI choice after finish", nil)
		}

		for _, choice := range event.Choices {
			if finish != "" &&
				(choice.Delta.Content != "" || choice.Delta.Refusal != "" || len(choice.Delta.ToolCalls) != 0 || len(choice.Delta.FunctionCall) != 0) {
				return failedOpenAIInvocation(result, "OpenAI content after finish", nil)
			}

			if len(choice.Delta.FunctionCall) != 0 {
				return failedOpenAIInvocation(result, "legacy OpenAI function calls unsupported", nil)
			}

			if choice.Delta.Content != "" {
				responseBytes += len(choice.Delta.Content)

				contentCount++
				if contentCount > 4096 {
					return failedOpenAIInvocation(result, "too many OpenAI content deltas", nil)
				}

				result.Content = append(result.Content, ai.ContentBlock{Text: choice.Delta.Content})
			}

			if choice.Delta.Refusal != "" {
				responseBytes += len(choice.Delta.Refusal)

				contentCount++
				if contentCount > 4096 {
					return failedOpenAIInvocation(result, "too many OpenAI content deltas", nil)
				}

				result.Content = append(result.Content, ai.ContentBlock{Text: choice.Delta.Refusal})
			}

			for _, delta := range choice.Delta.ToolCalls {
				if finish != "" {
					return failedOpenAIInvocation(result, "OpenAI tool call after finish", nil)
				}

				if delta.Index < 0 || (delta.Type != "" && delta.Type != "function") {
					return failedOpenAIInvocation(result, "unsupported OpenAI tool call type/index", nil)
				}

				current := calls[delta.Index]
				if current == nil {
					callCount++
					if callCount > 128 {
						return failedOpenAIInvocation(result, "too many OpenAI tool calls", nil)
					}

					current = &call{}
					calls[delta.Index] = current
				}

				if delta.ID != "" {
					if current.id != "" && current.id != delta.ID {
						return failedOpenAIInvocation(result, "OpenAI tool call ID changed", nil)
					}

					current.id = delta.ID
				}

				if delta.Function.Name != "" {
					current.name += delta.Function.Name
				}

				current.args.WriteString(delta.Function.Arguments)
				responseBytes += len(delta.Function.Name) + len(delta.Function.Arguments)
			}

			if responseBytes > 4<<20 {
				return failedOpenAIInvocation(result, "OpenAI response exceeds size limit", nil)
			}

			if choice.FinishReason != nil {
				if *choice.FinishReason == "" {
					return failedOpenAIInvocation(result, "empty OpenAI finish reason", nil)
				}

				if finish != "" {
					return failedOpenAIInvocation(result, "duplicate OpenAI finish reason", nil)
				}

				finish = *choice.FinishReason
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return failedOpenAIInvocation(result, "read OpenAI stream", err)
	}

	if !seenDone || finish == "" {
		result.Stop = ai.StopIncomplete
		result.Usage.Certainty = ai.UsageUnknown
		result.Err = ai.ErrIncomplete

		return result, ai.ErrIncomplete
	}

	result.RawStop = finish
	result.Stop = openAIStop(finish)
	if result.Stop == ai.StopUnknown {
		return failedOpenAIInvocation(result, "unsupported OpenAI finish reason", nil)
	}

	indices := make([]int, 0, len(calls))
	for index := range calls {
		indices = append(indices, index)
	}

	sort.Ints(indices)

	ids := map[string]bool{}

	for _, index := range indices {
		current := calls[index]
		args := []byte(current.args.String())
		if current.id == "" || current.name == "" || !json.Valid(args) || ids[current.id] {
			return failedOpenAIInvocation(result, "incomplete or invalid OpenAI tool call", nil)
		}

		ids[current.id] = true
		result.ToolCalls = append(
			result.ToolCalls,
			ai.ToolCall{ID: current.id, Name: current.name, Arguments: json.RawMessage(bytes.Clone(args))},
		)
	}

	if len(result.ToolCalls) > 0 && result.Stop != ai.StopToolCalls {
		return failedOpenAIInvocation(result, "OpenAI tool calls ended without tool_calls stop", nil)
	}

	if finish == "tool_calls" && len(result.ToolCalls) == 0 {
		return failedOpenAIInvocation(result, "OpenAI tool_calls finish without calls", nil)
	}

	return result, nil
}

func recordOpenAIUsage(
	result *ai.InvocationResult,
	usage *openAIUsage,
	input, output **int64,
	conflict *bool,
	raw json.RawMessage,
) error {
	if usage.Prompt != nil && *usage.Prompt < 0 || usage.Completion != nil && *usage.Completion < 0 {
		return errors.New("negative counter")
	}

	if *input != nil && usage.Prompt != nil && **input != *usage.Prompt ||
		*output != nil && usage.Completion != nil && **output != *usage.Completion {
		*conflict = true
	}

	if usage.Prompt != nil {
		*input = usage.Prompt
	}

	if usage.Completion != nil {
		*output = usage.Completion
	}

	certainty := ai.UsageUnknown
	if !*conflict && (*input != nil || *output != nil) {
		certainty = ai.UsagePartial
	}

	if *input != nil && *output != nil && !*conflict {
		certainty = ai.UsageFinal
	}

	previousCache, err := mergeOpenAICache(usage, result.Usage.CachedInput, *input, conflict)
	if err != nil {
		return err
	}

	if *conflict {
		certainty = ai.UsageUnknown
	}

	result.Usage = ai.Usage{
		Certainty:   certainty,
		Provider:    "openai",
		Raw:         raw,
		CachedInput: previousCache,
		InputKnown:  *input != nil,
		OutputKnown: *output != nil,
	}
	if *input != nil {
		result.Usage.Input = **input
	}

	if *output != nil {
		result.Usage.Output = **output
	}

	return nil
}

func appendOpenAIUsageEvidence(previous json.RawMessage, event string) json.RawMessage {
	const maxEvidence = 64 << 10

	if len(previous) == 0 {
		previous = json.RawMessage("[]")
	}

	if len(previous)+len(event)+1 > maxEvidence {
		return previous
	}

	evidence := append([]byte(nil), previous[:len(previous)-1]...)
	if len(previous) > 2 {
		evidence = append(evidence, ',')
	}

	evidence = append(evidence, event...)

	return append(evidence, ']')
}

func mergeOpenAICache(usage *openAIUsage, previous, input *int64, conflict *bool) (*int64, error) {
	if usage.Details == nil || usage.Details.Cached == nil {
		return previous, nil
	}

	cached := usage.Details.Cached
	if *cached < 0 || (input != nil && *cached > *input) {
		return nil, errors.New("invalid cached counter")
	}

	if previous != nil && *previous != *cached {
		*conflict = true
	}

	return cached, nil
}

func openAIStop(reason string) ai.StopReason {
	switch reason {
	case "stop":
		return ai.StopFinal
	case "tool_calls":
		return ai.StopToolCalls
	case "length":
		return ai.StopLength
	case "content_filter":
		return ai.StopRefusal
	default:
		return ai.StopUnknown
	}
}

func failedOpenAIInvocation(result ai.InvocationResult, message string, cause error) (ai.InvocationResult, error) {
	result.Stop = ai.StopFailed

	result.ToolCalls = nil
	result.Usage.Certainty = ai.UsageUnknown
	if cause != nil {
		result.Err = fmt.Errorf("%s: %w", message, cause)
		return result, result.Err
	}

	result.Err = errors.New(message)

	return result, result.Err
}
