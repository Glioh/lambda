package ai_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/ai/anthropic"
	"github.com/Glioh/lambda/apps/api/internal/ai/mockllm"
	"github.com/Glioh/lambda/apps/api/internal/ai/openai"
)

type streamScenario struct {
	ID           string            `json:"id"`
	Events       []json.RawMessage `json:"events"`
	Terminator   string            `json:"terminator"`
	Continuation json.RawMessage   `json:"continuation"`
}

func TestOpenAIWireStreams(t *testing.T) {
	var fixture struct {
		Scenarios []streamScenario `json:"scenarios"`
	}

	data, err := agentContractFixtures.ReadFile("testdata/agent-contract-v1/openai-wire.json")
	if err != nil || json.Unmarshal(data, &fixture) != nil {
		t.Fatalf("read OpenAI fixture: %v", err)
	}

	for _, scenario := range fixture.Scenarios {
		t.Run(scenario.ID, func(t *testing.T) {
			var wire strings.Builder

			for _, event := range scenario.Events {
				var compact bytes.Buffer
				if err := json.Compact(&compact, event); err != nil {
					t.Fatal(err)
				}

				fmt.Fprintf(&wire, "data: %s\n\n", compact.Bytes())
			}

			if scenario.Terminator != "" {
				fmt.Fprintf(&wire, "data: %s\n\n", scenario.Terminator)
			}

			result, parseErr := openai.DecodeOpenAIStream(strings.NewReader(wire.String()), "logical-1", "attempt-1")
			if result.InvocationID != "logical-1" || result.AttemptID != "attempt-1" {
				t.Fatalf("identity lost: %+v", result)
			}

			switch scenario.ID {
			case "complete-parallel":
				if parseErr != nil || result.Stop != ai.StopToolCalls || len(result.ToolCalls) != 2 ||
					result.ToolCalls[0].ID != "call-a" || result.ToolCalls[1].ID != "call-b" || result.Usage.Certainty != ai.UsageFinal {
					t.Fatalf("parallel calls not normalized: result=%+v err=%v", result, parseErr)
				}
			case "length-stop":
				if parseErr != nil || result.Stop != ai.StopLength || len(result.ToolCalls) != 0 {
					t.Fatalf("length stop: result=%+v err=%v", result, parseErr)
				}
			case "refusal-stop":
				if parseErr != nil || result.Stop != ai.StopRefusal || len(result.ToolCalls) != 0 {
					t.Fatalf("refusal stop: result=%+v err=%v", result, parseErr)
				}
			case "usage-unknown":
				if parseErr != nil || result.Usage.Certainty != ai.UsageUnknown {
					t.Fatalf("unknown usage: result=%+v err=%v", result, parseErr)
				}
			case "partial-interrupted":
				if !errors.Is(parseErr, ai.ErrIncomplete) || len(result.ToolCalls) != 0 ||
					result.Stop != ai.StopIncomplete {
					t.Fatalf("partial call accepted: result=%+v err=%v", result, parseErr)
				}
			default:
				if parseErr == nil || result.Stop != ai.StopFailed || len(result.ToolCalls) != 0 {
					t.Fatalf("invalid wire accepted: result=%+v err=%v", result, parseErr)
				}
			}
		})
	}
}

func TestAnthropicWireStreams(t *testing.T) {
	var fixture struct {
		Scenarios []streamScenario `json:"scenarios"`
	}

	data, err := agentContractFixtures.ReadFile("testdata/agent-contract-v1/anthropic-wire.json")
	if err != nil || json.Unmarshal(data, &fixture) != nil {
		t.Fatalf("read Anthropic fixture: %v", err)
	}

	for _, scenario := range fixture.Scenarios {
		t.Run(scenario.ID, func(t *testing.T) {
			var wire strings.Builder

			for _, event := range scenario.Events {
				var compact bytes.Buffer
				if err := json.Compact(&compact, event); err != nil {
					t.Fatal(err)
				}

				fmt.Fprintf(&wire, "data: %s\n\n", compact.Bytes())
			}

			result, parseErr := anthropic.DecodeAnthropicStream(
				strings.NewReader(wire.String()),
				"logical-2",
				"attempt-2",
			)
			if result.InvocationID != "logical-2" || result.AttemptID != "attempt-2" {
				t.Fatalf("identity lost: %+v", result)
			}

			switch scenario.ID {
			case "complete-parallel":
				if parseErr != nil || result.Stop != ai.StopToolCalls || len(result.ToolCalls) != 2 ||
					result.ToolCalls[0].ID != "toolu-a" || result.ToolCalls[1].ID != "toolu-b" || result.Usage.Certainty != ai.UsageFinal {
					t.Fatalf("parallel calls not normalized: result=%+v err=%v", result, parseErr)
				}
			case "partial-interrupted":
				if !errors.Is(parseErr, ai.ErrIncomplete) || result.Stop != ai.StopIncomplete ||
					len(result.ToolCalls) != 0 {
					t.Fatalf("partial call accepted: result=%+v err=%v", result, parseErr)
				}
			case "length-stop", "refusal-stop", "usage-unknown":
				if parseErr != nil || result.Usage.Certainty != expectedUsage(scenario.ID) {
					t.Fatalf("terminal result: result=%+v err=%v", result, parseErr)
				}
			case "pause-turn":
				if parseErr != nil || result.Stop != ai.StopPaused || result.Continuation != nil ||
					len(result.ToolCalls) != 0 {
					t.Fatalf("pause invented resumable state: result=%+v err=%v", result, parseErr)
				}
			default:
				if parseErr == nil || result.Stop != ai.StopFailed || len(result.ToolCalls) != 0 {
					t.Fatalf("unsupported or invalid wire accepted: result=%+v err=%v", result, parseErr)
				}
			}
		})
	}
}

func expectedUsage(id string) ai.UsageCertainty {
	if id == "usage-unknown" {
		return ai.UsageUnknown
	}

	return ai.UsageFinal
}

func TestValidateInvocationRejectsIdentityAndPairingErrors(t *testing.T) {
	call := ai.ToolCall{ID: "call-1", Name: "lookup", Arguments: json.RawMessage(`{"q":"x"}`)}
	base := ai.InvocationRequest{InvocationID: "i1", AttemptID: "a1", Messages: []ai.InvocationMessage{{
		Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{call},
	}}}
	result := ai.InvocationResult{
		InvocationID: "i1",
		AttemptID:    "a1",
		Stop:         ai.StopFinal,
		Usage:        ai.Usage{Certainty: ai.UsageFinal},
	}

	for name, change := range map[string]func(*ai.InvocationRequest, *ai.InvocationResult){
		"identity":       func(_ *ai.InvocationRequest, r *ai.InvocationResult) { r.AttemptID = "other" },
		"missing-result": func(_ *ai.InvocationRequest, _ *ai.InvocationResult) {},
		"unknown-result": func(q *ai.InvocationRequest, _ *ai.InvocationResult) {
			q.Messages = append(q.Messages, ai.InvocationMessage{Role: ai.RoleTool, ToolResult: &ai.ToolResult{CallID: "foreign", Value: json.RawMessage(`null`)}})
		},
		"malformed-result": func(q *ai.InvocationRequest, _ *ai.InvocationResult) {
			q.Messages = append(q.Messages, ai.InvocationMessage{Role: ai.RoleTool, ToolResult: &ai.ToolResult{CallID: "call-1", Value: json.RawMessage(`{broken`)}})
		},
		"duplicate-result": func(q *ai.InvocationRequest, _ *ai.InvocationResult) {
			q.Messages = append(q.Messages, ai.InvocationMessage{Role: ai.RoleTool, ToolResult: &ai.ToolResult{CallID: "call-1", Value: json.RawMessage(`null`)}})
			q.Messages = append(q.Messages, ai.InvocationMessage{Role: ai.RoleTool, ToolResult: &ai.ToolResult{CallID: "call-1", Value: json.RawMessage(`null`)}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			request, got := base, result
			change(&request, &got)

			if ai.ValidateInvocation(request, got) == nil {
				t.Fatal("invalid invocation accepted")
			}
		})
	}
}

func TestSemanticMockPreservesAttemptAndCancellation(t *testing.T) {
	continuation := &ai.Continuation{Provider: "local", Version: "mock-v1", Bytes: []byte("private opaque bytes")}
	model := mockllm.Semantic{
		Result: ai.InvocationResult{
			Stop:         ai.StopFinal,
			Usage:        ai.Usage{Certainty: ai.UsageUnknown},
			Continuation: continuation,
		},
	}

	got, err := model.Invoke(t.Context(), ai.InvocationRequest{InvocationID: "inv-1", AttemptID: "attempt-1"})
	if err != nil || got.InvocationID != "inv-1" || got.AttemptID != "attempt-1" ||
		got.Continuation == nil || got.Continuation.Provider != continuation.Provider ||
		string(got.Continuation.Bytes) != string(continuation.Bytes) {
		t.Fatalf("mock identity result=%+v err=%v", got, err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	got, err = model.Invoke(ctx, ai.InvocationRequest{InvocationID: "inv-1", AttemptID: "attempt-2"})
	if !errors.Is(err, context.Canceled) || !got.Cancelled || got.Stop != ai.StopCancelled ||
		got.Usage.Certainty != ai.UsageUnknown {
		t.Fatalf("mock cancellation result=%+v err=%v", got, err)
	}
}
