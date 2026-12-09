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

// DecodeOpenAIStream normalizes a complete OpenAI Chat Completions SSE stream. It is
// intentionally a decoder only; semantic invocations are not enabled on the live adapter.
//
//nolint:gocognit // Ordered deltas must be assembled in one pass to preserve stream identity.
func DecodeOpenAIStream(reader io.Reader, invocationID, attemptID string) (ai.InvocationResult, error) {
	result := ai.InvocationResult{
		InvocationID: invocationID,
		AttemptID:    attemptID,
		Usage:        ai.Usage{Certainty: ai.UsageUnknown},
	}

	type call struct {
		id, name string
		args     strings.Builder
	}

	calls := map[int]*call{}

	var finish string

	seenDone := false
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 1<<20)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") || !strings.HasPrefix(line, "data:") {
			continue
		}

		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			seenDone = true
			break
		}

		var event struct {
			Choices []struct {
				Delta struct {
					Content   string `json:"content"`
					Refusal   string `json:"refusal"`
					ToolCalls []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
			Usage *struct {
				Prompt     int64 `json:"prompt_tokens"`
				Completion int64 `json:"completion_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			return failedOpenAIInvocation(result, "malformed OpenAI stream event", err)
		}

		if event.Usage != nil {
			result.Usage = ai.Usage{
				Certainty: ai.UsageFinal,
				Input:     event.Usage.Prompt,
				Output:    event.Usage.Completion,
				Provider:  "openai",
				Raw:       json.RawMessage(data),
			}
		}

		for _, choice := range event.Choices {
			if choice.Delta.Content != "" {
				result.Content = append(result.Content, ai.ContentBlock{Text: choice.Delta.Content})
			}

			if choice.Delta.Refusal != "" {
				result.Content = append(result.Content, ai.ContentBlock{Text: choice.Delta.Refusal})
			}

			for _, delta := range choice.Delta.ToolCalls {
				current := calls[delta.Index]
				if current == nil {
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
			}

			if choice.FinishReason != nil {
				if finish != "" && finish != *choice.FinishReason {
					return failedOpenAIInvocation(result, "conflicting OpenAI finish reasons", nil)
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
		if current.id == "" || current.name == "" || !json.Valid(args) || !ai.ValidJSONValue(args) || ids[current.id] {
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
