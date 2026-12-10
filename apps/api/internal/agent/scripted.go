package agent

import (
	"context"
	"encoding/json"

	"github.com/Glioh/lambda/apps/api/internal/ai"
)

// ScriptedModel is the deterministic mock model behind the engineering agent routes. Scenario
// "zero" answers at once; "one" and "batch" request one or two mock reads first.
type ScriptedModel struct{ Scenario string }

// Invoke implements ai.InvocationModel.
func (m ScriptedModel) Invoke(ctx context.Context, req ai.InvocationRequest) (ai.InvocationResult, error) {
	if err := ctx.Err(); err != nil {
		return ai.InvocationResult{
			InvocationID: req.InvocationID,
			AttemptID:    req.AttemptID,
			Stop:         ai.StopCancelled,
			Cancelled:    true,
			Err:          err,
		}, err
	}

	toolResult := false

	for _, message := range req.Messages {
		if message.ToolResult != nil {
			toolResult = true
		}
	}

	result := ai.InvocationResult{
		InvocationID: req.InvocationID,
		AttemptID:    req.AttemptID,
		Usage:        ai.Usage{Certainty: ai.UsageFinal},
	}
	if !toolResult && m.Scenario != "zero" {
		result.Stop = ai.StopToolCalls
		result.ToolCalls = []ai.ToolCall{
			{ID: "mock-alpha", Name: "mock.v1.read", Arguments: json.RawMessage(`{"key":"alpha"}`)},
		}
		if m.Scenario == "batch" {
			result.ToolCalls = append(
				result.ToolCalls,
				ai.ToolCall{ID: "mock-beta", Name: "mock.v1.read", Arguments: json.RawMessage(`{"key":"beta"}`)},
			)
		}

		return result, nil
	}

	result.Stop = ai.StopFinal
	result.Content = []ai.ContentBlock{{Text: "The deterministic mock task completed."}}

	return result, nil
}

// ScriptedModelFor returns the scripted model named by a committed start request's scenario.
func ScriptedModelFor(request []byte) (ai.InvocationModel, error) {
	var body struct {
		Scenario string `json:"scenario"`
	}

	if json.Unmarshal(request, &body) != nil ||
		(body.Scenario != "zero" && body.Scenario != "one" && body.Scenario != "batch") {
		return nil, ErrInvalidRequest
	}

	return ScriptedModel{Scenario: body.Scenario}, nil
}
