package ai

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// ValidateInvocation checks the invariants that must hold before model output can be
// consumed. In particular, a tool result must pair once with an earlier complete call.
func ValidateInvocation(request InvocationRequest, result InvocationResult) error {
	if request.InvocationID == "" || request.AttemptID == "" ||
		result.InvocationID != request.InvocationID || result.AttemptID != request.AttemptID {
		return errors.New("invocation identity mismatch")
	}

	if result.Err != nil || result.Cancelled || result.Stop == StopCancelled || result.Stop == StopFailed ||
		result.Stop == StopIncomplete || result.Stop == StopPaused || result.Stop == StopUnknown {
		return errors.New("invocation did not complete")
	}

	if result.Stop != StopToolCalls && len(result.ToolCalls) != 0 {
		return errors.New("tool calls require a tool_calls stop")
	}

	if result.Stop == StopToolCalls && len(result.ToolCalls) == 0 {
		return errors.New("tool_calls stop without complete calls")
	}

	if err := validateToolHistory(request.Messages); err != nil {
		return err
	}

	return validateOutputCalls(result)
}

func validateToolHistory(messages []InvocationMessage) error {
	seen := make(map[string]bool)

	for _, message := range messages {
		if err := validateToolMessage(seen, message); err != nil {
			return err
		}
	}

	for _, paired := range seen {
		if !paired {
			return errors.New("missing tool result")
		}
	}

	return nil
}

func validateToolMessage(seen map[string]bool, message InvocationMessage) error {
	if message.Role == RoleAssistant {
		for _, call := range message.ToolCalls {
			if call.ID == "" || seen[call.ID] {
				return errors.New("missing or duplicate tool call ID")
			}

			seen[call.ID] = false
		}
	}

	if message.ToolResult == nil {
		return nil
	}

	if message.Role != RoleTool || message.ToolResult.CallID == "" ||
		!json.Valid(message.ToolResult.Value) || !ValidJSONValue(message.ToolResult.Value) {
		return errors.New("invalid tool result")
	}

	paired, ok := seen[message.ToolResult.CallID]
	if !ok || paired {
		return errors.New("unknown or duplicate tool result ID")
	}

	seen[message.ToolResult.CallID] = true

	return nil
}

func validateOutputCalls(result InvocationResult) error {
	ids := make(map[string]bool, len(result.ToolCalls))
	for _, call := range result.ToolCalls {
		if call.ID == "" || call.Name == "" || ids[call.ID] || !json.Valid(call.Arguments) ||
			!ValidJSONValue(call.Arguments) {
			return fmt.Errorf("invalid or duplicate provider tool call %q", call.ID)
		}

		ids[call.ID] = true
	}

	if result.Stop == StopToolCalls && len(result.ToolCalls) == 0 {
		return errors.New("tool_calls stop without complete tool calls")
	}

	if result.Usage.Certainty == "" {
		return errors.New("usage certainty is required")
	}

	return nil
}

// ValidJSONValue reports whether value contains exactly one complete JSON value.
func ValidJSONValue(value []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(value))

	var item json.RawMessage
	if decoder.Decode(&item) != nil {
		return false
	}

	return errors.Is(decoder.Decode(&item), io.EOF)
}
