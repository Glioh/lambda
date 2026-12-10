package anthropic

import (
	"bufio"
	"bytes"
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
	const maxStreamBytes = 8 << 20

	result := ai.InvocationResult{
		InvocationID: invocationID,
		AttemptID:    attemptID,
		Usage:        ai.Usage{Certainty: ai.UsageUnknown},
	}

	stream, readErr := io.ReadAll(io.LimitReader(reader, maxStreamBytes+1))
	if readErr != nil {
		return failedAnthropicInvocation(result, "read Anthropic stream", readErr)
	}

	if len(stream) > maxStreamBytes {
		return failedAnthropicInvocation(result, "Anthropic stream exceeds size limit", nil)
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

	var inputUsage, outputUsage *int64

	usageConflict := false

	var usageEvidence json.RawMessage

	responseBytes, blockCount := 0, 0
	scanner := bufio.NewScanner(bytes.NewReader(stream))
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
				Input  *int64 `json:"input_tokens"`
				Output *int64 `json:"output_tokens"`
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

		if terminal {
			return failedAnthropicInvocation(result, "Anthropic event after terminal", nil)
		}

		if !started && kind != "message_start" {
			return failedAnthropicInvocation(result, "Anthropic event before message_start", nil)
		}

		switch kind {
		case "message_start":
			if started {
				return failedAnthropicInvocation(result, "duplicate Anthropic message_start", nil)
			}

			started = true

			if event.Message != nil && len(event.Message.Usage) != 0 {
				var usage struct {
					Input *int64 `json:"input_tokens"`
				}
				if err := json.Unmarshal(event.Message.Usage, &usage); err != nil {
					return failedAnthropicInvocation(result, "malformed Anthropic usage", err)
				}

				inputUsage = usage.Input
			} else if event.Usage != nil {
				inputUsage = event.Usage.Input
			}

			if inputUsage != nil && *inputUsage < 0 {
				return failedAnthropicInvocation(result, "negative Anthropic usage counter", nil)
			}

			usageEvidence = appendAnthropicUsageEvidence(usageEvidence, data)
			result.Usage = anthropicUsage(inputUsage, outputUsage, false, usageEvidence)
		case "content_block_start":
			if event.Index < 0 {
				return failedAnthropicInvocation(result, "negative Anthropic block index", nil)
			}

			if _, exists := blocks[event.Index]; exists {
				return failedAnthropicInvocation(result, "duplicate Anthropic content block index", nil)
			}

			blockCount++
			if blockCount > 128 {
				return failedAnthropicInvocation(result, "too many Anthropic content blocks", nil)
			}

			if event.ContentBlock.Type != "text" && event.ContentBlock.Type != "tool_use" {
				return failedAnthropicInvocation(result, "unsupported Anthropic content block", nil)
			}

			responseBytes += len(event.ContentBlock.Input)
			if responseBytes > 4<<20 {
				return failedAnthropicInvocation(result, "Anthropic response exceeds size limit", nil)
			}

			blocks[event.Index] = &block{
				kind:  event.ContentBlock.Type,
				id:    event.ContentBlock.ID,
				name:  event.ContentBlock.Name,
				input: event.ContentBlock.Input,
			}
		case "content_block_delta":
			if event.Index < 0 {
				return failedAnthropicInvocation(result, "negative Anthropic block index", nil)
			}

			current := blocks[event.Index]
			if current == nil || current.stopped {
				return failedAnthropicInvocation(result, "Anthropic delta without open content block", nil)
			}

			switch event.Delta.Type {
			case "input_json_delta":
				if current.kind != "tool_use" {
					return failedAnthropicInvocation(result, "JSON delta for non-tool Anthropic block", nil)
				}

				current.args.WriteString(event.Delta.Partial)
				current.hasArgumentDelta = true
			case "text_delta":
				if current.kind != "text" {
					return failedAnthropicInvocation(result, "text delta for non-text Anthropic block", nil)
				}

				current.text.WriteString(event.Delta.Text)
			default:
				return failedAnthropicInvocation(result, "unsupported Anthropic content delta", nil)
			}

			responseBytes += len(event.Delta.Text) + len(event.Delta.Partial)
			if responseBytes > 4<<20 {
				return failedAnthropicInvocation(result, "Anthropic response exceeds size limit", nil)
			}
		case "content_block_stop":
			if event.Index < 0 {
				return failedAnthropicInvocation(result, "negative Anthropic block index", nil)
			}

			current := blocks[event.Index]
			if current == nil || current.stopped {
				return failedAnthropicInvocation(result, "unknown or duplicate Anthropic block stop", nil)
			}

			current.stopped = true
		case "message_delta":
			if event.Delta.Stop != nil {
				if stop != "" {
					return failedAnthropicInvocation(result, "duplicate Anthropic stop reason", nil)
				}

				stop = *event.Delta.Stop
			}

			if event.Usage != nil {
				if (event.Usage.Input != nil && *event.Usage.Input < 0) ||
					(event.Usage.Output != nil && *event.Usage.Output < 0) {
					return failedAnthropicInvocation(result, "negative Anthropic usage counter", nil)
				}

				if inputUsage != nil && event.Usage.Input != nil && *inputUsage != *event.Usage.Input ||
					outputUsage != nil && event.Usage.Output != nil && *outputUsage != *event.Usage.Output {
					usageConflict = true
				}

				if event.Usage.Input != nil {
					inputUsage = event.Usage.Input
				}

				if event.Usage.Output != nil {
					outputUsage = event.Usage.Output
				}

				usageEvidence = appendAnthropicUsageEvidence(usageEvidence, data)
				result.Usage = anthropicUsage(inputUsage, outputUsage, usageConflict, usageEvidence)
			}
		case "message_stop":
			if terminal {
				return failedAnthropicInvocation(result, "duplicate Anthropic message_stop", nil)
			}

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

			if current.id == "" || current.name == "" || ids[current.id] || !json.Valid(args) {
				return failedAnthropicInvocation(result, "incomplete or invalid Anthropic tool call", nil)
			}

			ids[current.id] = true
			result.ToolCalls = append(
				result.ToolCalls,
				ai.ToolCall{ID: current.id, Name: current.name, Arguments: json.RawMessage(args)},
			)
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

func anthropicUsage(input, output *int64, conflict bool, raw json.RawMessage) ai.Usage {
	certainty := ai.UsageUnknown
	if !conflict && (input != nil || output != nil) {
		certainty = ai.UsagePartial
	}

	if input != nil && output != nil && !conflict {
		certainty = ai.UsageFinal
	}

	usage := ai.Usage{
		Certainty:   certainty,
		Provider:    "anthropic",
		Raw:         raw,
		InputKnown:  input != nil,
		OutputKnown: output != nil,
	}
	if input != nil {
		usage.Input = *input
	}

	if output != nil {
		usage.Output = *output
	}

	return usage
}

func appendAnthropicUsageEvidence(previous json.RawMessage, event string) json.RawMessage {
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
