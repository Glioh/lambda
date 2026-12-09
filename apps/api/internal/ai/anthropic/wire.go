package anthropic

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Glioh/lambda/apps/api/internal/ai"
)

// DecodeAnthropicStream normalizes a complete Anthropic Messages SSE stream. It is a
// decoder only; provider-hosted continuation and tool execution remain unsupported.
//
//nolint:gocognit // Ordered events share block and terminal state that must not be split across passes.
func DecodeAnthropicStream(reader io.Reader, invocationID, attemptID string) (ai.InvocationResult, error) {
	result := ai.InvocationResult{
		InvocationID: invocationID,
		AttemptID:    attemptID,
		Usage:        ai.Usage{Certainty: ai.UsageUnknown},
	}

	type block struct {
		kind, id, name   string
		text, args       strings.Builder
		input            json.RawMessage
		hasArgumentDelta bool
		stopped          bool
	}

	blocks := map[int]*block{}

	var stop string

	started, terminal := false, false
	inputUsageKnown := false
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 1<<20)

	var eventType string

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		if after, ok := strings.CutPrefix(line, "event:"); ok {
			eventType = strings.TrimSpace(after)
			continue
		}

		if !strings.HasPrefix(line, "data:") {
			continue
		}

		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))

		var event struct {
			Type         string `json:"type"`
			Index        int    `json:"index"`
			ContentBlock struct {
				Type  string          `json:"type"`
				ID    string          `json:"id"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			} `json:"content_block"`
			Delta struct {
				Type    string  `json:"type"`
				Text    string  `json:"text"`
				Partial string  `json:"partial_json"`
				Stop    *string `json:"stop_reason"`
			} `json:"delta"`
			Usage *struct {
				Input  int64 `json:"input_tokens"`
				Output int64 `json:"output_tokens"`
			} `json:"usage"`
			Message *struct {
				Usage json.RawMessage `json:"usage"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			return failedAnthropicInvocation(result, "malformed Anthropic stream event", err)
		}

		kind := event.Type
		if kind == "" {
			kind = eventType
		}

		eventType = ""

		switch kind {
		case "message_start":
			started = true

			if event.Message != nil && len(event.Message.Usage) != 0 {
				var usage struct {
					Input int64 `json:"input_tokens"`
				}
				if err := json.Unmarshal(event.Message.Usage, &usage); err != nil {
					return failedAnthropicInvocation(result, "malformed Anthropic usage", err)
				}

				result.Usage = ai.Usage{
					Certainty: ai.UsagePartial,
					Input:     usage.Input,
					Provider:  "anthropic",
					Raw:       json.RawMessage(data),
				}
				inputUsageKnown = true
			} else if event.Usage != nil {
				result.Usage = ai.Usage{
					Certainty: ai.UsagePartial,
					Input:     event.Usage.Input,
					Provider:  "anthropic",
					Raw:       json.RawMessage(data),
				}
				inputUsageKnown = true
			}
		case "content_block_start":
			if _, exists := blocks[event.Index]; exists {
				return failedAnthropicInvocation(result, "duplicate Anthropic content block index", nil)
			}

			blocks[event.Index] = &block{
				kind:  event.ContentBlock.Type,
				id:    event.ContentBlock.ID,
				name:  event.ContentBlock.Name,
				input: event.ContentBlock.Input,
			}
		case "content_block_delta":
			current := blocks[event.Index]
			if current == nil || current.stopped {
				return failedAnthropicInvocation(result, "Anthropic delta without open content block", nil)
			}

			switch event.Delta.Type {
			case "input_json_delta":
				current.args.WriteString(event.Delta.Partial)
				current.hasArgumentDelta = true
			case "text_delta":
				current.text.WriteString(event.Delta.Text)
			}
		case "content_block_stop":
			current := blocks[event.Index]
			if current == nil || current.stopped {
				return failedAnthropicInvocation(result, "unknown or duplicate Anthropic block stop", nil)
			}

			current.stopped = true
		case "message_delta":
			if event.Delta.Stop != nil {
				stop = *event.Delta.Stop
			}

			if event.Usage != nil {
				certainty := ai.UsagePartial
				if inputUsageKnown {
					certainty = ai.UsageFinal
				}

				result.Usage = ai.Usage{
					Certainty: certainty,
					Input:     result.Usage.Input,
					Output:    event.Usage.Output,
					Provider:  "anthropic",
					Raw:       json.RawMessage(data),
				}
			}
		case "message_stop":
			terminal = true
		case "error":
			return failedAnthropicInvocation(result, "Anthropic stream error", nil)
		default:
			return failedAnthropicInvocation(result, "unknown Anthropic stream event", nil)
		}
	}

	if err := scanner.Err(); err != nil {
		return failedAnthropicInvocation(result, "read Anthropic stream", err)
	}

	if !started || !terminal || stop == "" {
		result.Stop = ai.StopIncomplete
		result.Usage.Certainty = ai.UsageUnknown
		result.Err = ai.ErrIncomplete

		return result, ai.ErrIncomplete
	}

	result.RawStop = stop
	result.Stop = anthropicStop(stop)
	if result.Stop == ai.StopUnknown {
		return failedAnthropicInvocation(result, "unsupported Anthropic stop reason", nil)
	}

	if result.Stop == ai.StopPaused {
		return result, nil
	}

	ids := map[string]bool{}

	for index := 0; index < len(blocks); index++ {
		current := blocks[index]
		if current == nil || !current.stopped {
			return failedAnthropicInvocation(result, "missing or interrupted Anthropic content block", nil)
		}

		if current.kind == "text" && current.text.Len() > 0 {
			result.Content = append(result.Content, ai.ContentBlock{Text: current.text.String()})
		}

		if current.kind == "tool_use" {
			args := current.input
			if current.hasArgumentDelta {
				args = []byte(current.args.String())
			}

			if current.id == "" || current.name == "" || ids[current.id] || !json.Valid(args) ||
				!ai.ValidJSONValue(args) {
				return failedAnthropicInvocation(result, "incomplete or invalid Anthropic tool call", nil)
			}

			ids[current.id] = true
			result.ToolCalls = append(
				result.ToolCalls,
				ai.ToolCall{ID: current.id, Name: current.name, Arguments: json.RawMessage(args)},
			)
		} else if current.kind != "text" {
			return failedAnthropicInvocation(result, "unsupported Anthropic content block", nil)
		}
	}

	if stop == "tool_use" && len(result.ToolCalls) == 0 {
		return failedAnthropicInvocation(result, "Anthropic tool_use stop without calls", nil)
	}

	if len(result.ToolCalls) > 0 && result.Stop != ai.StopToolCalls {
		return failedAnthropicInvocation(result, "Anthropic tool calls ended without tool_use stop", nil)
	}

	return result, nil
}

func anthropicStop(reason string) ai.StopReason {
	switch reason {
	case "end_turn":
		return ai.StopFinal
	case "tool_use":
		return ai.StopToolCalls
	case "max_tokens":
		return ai.StopLength
	case "refusal":
		return ai.StopRefusal
	case "pause_turn":
		return ai.StopPaused
	default:
		return ai.StopUnknown
	}
}

func failedAnthropicInvocation(result ai.InvocationResult, message string, cause error) (ai.InvocationResult, error) {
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
