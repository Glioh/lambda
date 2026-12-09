package ai

import (
	"encoding/json"
	"errors"
	"fmt"
)

// ValidateInvocation checks the invariants that must hold before model output can be
// consumed. In particular, a tool result must pair once with an earlier complete call.
func ValidateInvocation(request InvocationRequest, result InvocationResult) error {
	if request.InvocationID == "" || request.AttemptID == "" ||
		result.InvocationID != request.InvocationID || result.AttemptID != request.AttemptID {
		return errors.New("invocation identity mismatch")
	}

	switch result.Stop {
	case StopFinal, StopToolCalls, StopLength, StopRefusal:
	case StopPaused, StopCancelled, StopFailed, StopIncomplete, StopUnknown:
		return errors.New("invocation did not complete")
	default:
		return errors.New("unknown invocation stop reason")
	}

	if result.Err != nil || result.Cancelled {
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
	pending := 0

	for _, message := range messages {
		if message.Role != RoleTool && pending != 0 {
			return errors.New("tool results must immediately follow their calls")
		}

		if err := validateToolMessage(seen, message); err != nil {
			return err
		}

		if message.Role == RoleAssistant {
			pending += len(message.ToolCalls)
		}

		if message.Role == RoleTool {
			pending--
		}
	}

	if pending != 0 {
		return errors.New("missing tool result")
	}

	return nil
}

func validateToolMessage(seen map[string]bool, message InvocationMessage) error {
	if err := validateMessageToolFields(message); err != nil {
		return err
	}

	if message.Role == RoleAssistant {
		return validateAssistantCalls(seen, message.ToolCalls)
	}

	if message.Role != RoleTool {
		return nil
	}

	if message.ToolResult.CallID == "" || !json.Valid(message.ToolResult.Value) {
		return errors.New("invalid tool result")
	}

	paired, ok := seen[message.ToolResult.CallID]
	if !ok || paired {
		return errors.New("unknown or duplicate tool result ID")
	}

	seen[message.ToolResult.CallID] = true

	return nil
}

func validateMessageToolFields(message InvocationMessage) error {
	switch message.Role {
	case RoleSystem, RoleUser:
		if len(message.ToolCalls) != 0 || message.ToolResult != nil {
			return errors.New("tool data on non-assistant message")
		}
	case RoleAssistant:
		if message.ToolResult != nil {
			return errors.New("tool result on assistant message")
		}
	case RoleTool:
		if len(message.ToolCalls) != 0 || message.ToolResult == nil {
			return errors.New("tool message requires one result")
		}
	default:
		return errors.New("invalid invocation message role")
	}

	return nil
}

func validateAssistantCalls(seen map[string]bool, calls []ToolCall) error {
	for _, call := range calls {
		if call.ID == "" || call.Name == "" || hasID(seen, call.ID) || !json.Valid(call.Arguments) {
			return errors.New("missing or duplicate tool call ID")
		}

		seen[call.ID] = false
	}

	return nil
}

func validateOutputCalls(result InvocationResult) error {
	ids := make(map[string]bool, len(result.ToolCalls))
	for _, call := range result.ToolCalls {
		if call.ID == "" || call.Name == "" || ids[call.ID] || !json.Valid(call.Arguments) {
			return fmt.Errorf("invalid or duplicate provider tool call %q", call.ID)
		}

		ids[call.ID] = true
	}

	if result.Stop == StopToolCalls && len(result.ToolCalls) == 0 {
		return errors.New("tool_calls stop without complete tool calls")
	}

	switch result.Usage.Certainty {
	case UsageFinal, UsagePartial, UsageUnknown:
	default:
		return errors.New("invalid usage certainty")
	}

	if result.Usage.Input < 0 || result.Usage.Output < 0 {
		return errors.New("negative usage counter")
	}

	return nil
}

func hasID(seen map[string]bool, id string) bool {
	_, exists := seen[id]
	return exists
}
