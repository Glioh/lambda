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

type failingReader struct{ sent bool }

func (r *failingReader) Read(p []byte) (int, error) {
	if r.sent {
		return 0, errors.New("reader stopped")
	}

	r.sent = true

	return copy(
		p,
		"data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call-1\",\"function\":{\"name\":\"x\",\"arguments\":\"{}\"}}]}}]}\n\n",
	), nil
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

func TestOpenAIParserRejectsChoiceAndTerminalViolations(t *testing.T) {
	tests := map[string]string{
		"missing-index":        `{"choices":[{"delta":{"content":"x"},"finish_reason":"stop"}]}`,
		"other-choice":         `{"choices":[{"index":1,"delta":{"content":"x"},"finish_reason":"stop"}]}`,
		"multiple-choices":     `{"choices":[{"index":0,"delta":{}},{"index":0,"delta":{}}]}`,
		"duplicate-finish":     `{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		"legacy-function-call": `{"choices":[{"index":0,"delta":{"function_call":{"name":"x"}},"finish_reason":"stop"}]}`,
		"empty-usage":          `{"choices":[{"index":0,"delta":{"content":"x"},"finish_reason":"stop"}],"usage":{}}`,
	}
	for name, event := range tests {
		t.Run(name, func(t *testing.T) {
			wire := "data: " + event + "\n\n"
			if name == "duplicate-finish" {
				wire += "data: " + event + "\n\n"
			}

			if name == "empty-usage" {
				wire = "data: " + event + "\n\ndata: [DONE]\n\n"
			}

			result, err := openai.DecodeOpenAIStream(strings.NewReader(wire), "i", "a")
			if name == "empty-usage" {
				if err != nil || result.Usage.Certainty != ai.UsageUnknown {
					t.Fatalf("usage should remain unknown: %+v %v", result, err)
				}
			} else if err == nil || len(result.ToolCalls) != 0 {
				t.Fatalf("invalid stream accepted: %+v", result)
			}
		})
	}

	wire := "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"late\"}}]}\n\n"
	if _, err := openai.DecodeOpenAIStream(strings.NewReader(wire), "i", "a"); err == nil {
		t.Fatal("content after [DONE] accepted")
	}
}

func TestOpenAIUsageRequiresPresentConsistentCounters(t *testing.T) {
	for name, events := range map[string][]string{
		"explicit-zero": {`{"choices":[],"usage":{"prompt_tokens":0,"completion_tokens":0}}`},
		"conflicting": {
			`{"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":2}}`,
			`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			var wire strings.Builder
			for _, event := range events {
				fmt.Fprintf(&wire, "data: %s\n\n", event)
			}

			wire.WriteString(
				"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
			)

			result, err := openai.DecodeOpenAIStream(strings.NewReader(wire.String()), "i", "a")
			if err != nil {
				t.Fatal(err)
			}

			want := ai.UsageFinal

			if name == "conflicting" {
				want = ai.UsageUnknown
			}

			if result.Usage.Certainty != want ||
				name == "explicit-zero" && (result.Usage.Input != 0 || result.Usage.Output != 0) {
				t.Fatalf("usage certainty/value=%+v, want %s", result.Usage, want)
			}
		})
	}
}

func TestAnthropicParserRejectsBadStateAndHostedTools(t *testing.T) {
	start := `{"type":"message_start","message":{"usage":{"input_tokens":0}}}`
	goodEnd := `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`
	stop := `{"type":"message_stop"}`

	tests := map[string]string{
		"event-before-start":  `{"type":"message_stop"}`,
		"duplicate-start":     start + "\n" + start,
		"conflicting-stop":    start + "\n" + goodEnd + "\n" + `{"type":"message_delta","delta":{"stop_reason":"tool_use"}}` + "\n" + stop,
		"hosted-block":        start + "\n" + `{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"x","name":"web_search","input":{}}}` + "\n" + goodEnd + "\n" + stop,
		"delta-kind-mismatch": start + "\n" + `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n" + `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}` + "\n" + goodEnd + "\n" + stop,
		"content-after-stop":  start + "\n" + goodEnd + "\n" + stop + "\n" + `{"type":"message_delta","delta":{}}`,
		"empty-usage":         start + "\n" + goodEnd + "\n" + stop,
	}
	for name, events := range tests {
		t.Run(name, func(t *testing.T) {
			wire := ""
			for event := range strings.SplitSeq(events, "\n") {
				wire += "data: " + event + "\n\n"
			}

			result, err := anthropic.DecodeAnthropicStream(strings.NewReader(wire), "i", "a")
			if name == "empty-usage" {
				if err != nil || result.Usage.Certainty != ai.UsagePartial {
					t.Fatalf("missing output count should be partial: %+v %v", result, err)
				}
			} else if err == nil || len(result.ToolCalls) != 0 {
				t.Fatalf("invalid stream accepted: %+v", result)
			}
		})
	}
}

func TestAnthropicUsageAllowsExplicitZeroCounters(t *testing.T) {
	wire := "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":0}}}\n\n" +
		"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":0}}\n\n" +
		"data: {\"type\":\"message_stop\"}\n\n"

	result, err := anthropic.DecodeAnthropicStream(strings.NewReader(wire), "i", "a")
	if err != nil || result.Usage.Certainty != ai.UsageFinal || result.Usage.Input != 0 || result.Usage.Output != 0 {
		t.Fatalf("explicit zeros lost: result=%+v err=%v", result, err)
	}
}

func TestSemanticDecodersBoundManySmallEvents(t *testing.T) {
	var stream strings.Builder
	for range 800_000 {
		stream.WriteString(": keepalive\n")
	}

	if _, err := openai.DecodeOpenAIStream(strings.NewReader(stream.String()), "i", "a"); err == nil {
		t.Fatal("OpenAI stream byte limit not enforced")
	}

	if _, err := anthropic.DecodeAnthropicStream(strings.NewReader(stream.String()), "i", "a"); err == nil {
		t.Fatal("Anthropic stream byte limit not enforced")
	}
}

func TestSemanticDecodersDoNotReturnCallsAfterReaderError(t *testing.T) {
	for name, decode := range map[string]func(*failingReader) (ai.InvocationResult, error){
		"openai": func(r *failingReader) (ai.InvocationResult, error) { return openai.DecodeOpenAIStream(r, "i", "a") },
		"anthropic": func(r *failingReader) (ai.InvocationResult, error) {
			return anthropic.DecodeAnthropicStream(r, "i", "a")
		},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := decode(&failingReader{})
			if err == nil || len(result.ToolCalls) != 0 {
				t.Fatalf("calls survived reader failure: result=%+v err=%v", result, err)
			}
		})
	}
}

func TestSemanticMockReturnsConfiguredError(t *testing.T) {
	want := errors.New("configured mock failure")

	model := mockllm.Semantic{Result: ai.InvocationResult{Stop: ai.StopFinal}, Err: want}
	result, err := model.Invoke(t.Context(), ai.InvocationRequest{InvocationID: "i", AttemptID: "a"})
	if !errors.Is(err, want) || !errors.Is(result.Err, want) {
		t.Fatalf("configured failure result=%+v err=%v", result, err)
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
	result := ai.InvocationResult{
		InvocationID: "i1",
		AttemptID:    "a1",
		Stop:         ai.StopFinal,
		Usage:        ai.Usage{Certainty: ai.UsageFinal},
	}

	for name, change := range map[string]func(*ai.InvocationRequest, *ai.InvocationResult){
		"identity":       func(_ *ai.InvocationRequest, r *ai.InvocationResult) { r.AttemptID = "other" },
		"missing-result": func(q *ai.InvocationRequest, _ *ai.InvocationResult) { q.Messages = q.Messages[:1] },
		"duplicate-unpaired-call": func(q *ai.InvocationRequest, _ *ai.InvocationResult) {
			q.Messages[0].ToolCalls = append(q.Messages[0].ToolCalls, call)
			q.Messages = append(q.Messages, ai.InvocationMessage{Role: ai.RoleTool, ToolResult: &ai.ToolResult{CallID: "call-1", Value: json.RawMessage(`null`)}})
		},
		"unknown-role": func(q *ai.InvocationRequest, _ *ai.InvocationResult) {
			q.Messages = []ai.InvocationMessage{{Role: "bogus"}}
		},
		"tool-call-on-user": func(q *ai.InvocationRequest, _ *ai.InvocationResult) {
			q.Messages = []ai.InvocationMessage{{Role: ai.RoleUser, ToolCalls: []ai.ToolCall{call}}}
		},
		"missing-tool-result-payload": func(q *ai.InvocationRequest, _ *ai.InvocationResult) {
			q.Messages = append(q.Messages, ai.InvocationMessage{Role: ai.RoleTool})
		},
		"malformed-historical-call": func(q *ai.InvocationRequest, _ *ai.InvocationResult) {
			q.Messages[0].ToolCalls[0].Arguments = json.RawMessage(`{broken`)
		},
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
		"unknown-stop": func(_ *ai.InvocationRequest, r *ai.InvocationResult) { r.Stop = "provider-new-stop" },
		"empty-stop":   func(_ *ai.InvocationRequest, r *ai.InvocationResult) { r.Stop = "" },
		"unknown-usage": func(_ *ai.InvocationRequest, r *ai.InvocationResult) {
			r.Usage.Certainty = "probably-final"
		},
		"negative-usage": func(_ *ai.InvocationRequest, r *ai.InvocationResult) { r.Usage.Input = -1 },
		"malformed-produced-call": func(_ *ai.InvocationRequest, r *ai.InvocationResult) {
			r.Stop = ai.StopToolCalls
			r.ToolCalls = []ai.ToolCall{{ID: "new-call", Name: "lookup", Arguments: json.RawMessage(`{broken`)}}
		},
		"missing-produced-call-name": func(_ *ai.InvocationRequest, r *ai.InvocationResult) {
			r.Stop = ai.StopToolCalls
			r.ToolCalls = []ai.ToolCall{{ID: "new-call", Arguments: json.RawMessage(`{}`)}}
		},
		"duplicate-produced-call-id": func(_ *ai.InvocationRequest, r *ai.InvocationResult) {
			r.Stop = ai.StopToolCalls
			r.ToolCalls = []ai.ToolCall{call, call}
		},
	} {
		t.Run(name, func(t *testing.T) {
			request := ai.InvocationRequest{InvocationID: "i1", AttemptID: "a1", Messages: []ai.InvocationMessage{
				{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{call}},
				{Role: ai.RoleTool, ToolResult: &ai.ToolResult{CallID: "call-1", Value: json.RawMessage(`null`)}},
			}}
			got := result
			if err := ai.ValidateInvocation(request, got); err != nil {
				t.Fatalf("valid test baseline rejected: %v", err)
			}

			change(&request, &got)

			if ai.ValidateInvocation(request, got) == nil {
				t.Fatal("invalid invocation accepted")
			}
		})
	}
}

func TestValidateInvocationAcceptsParallelToolHistory(t *testing.T) {
	calls := []ai.ToolCall{
		{ID: "call-a", Name: "lookup", Arguments: json.RawMessage(`{"q":"a"}`)},
		{ID: "call-b", Name: "lookup", Arguments: json.RawMessage(`{"q":"b"}`)},
	}

	request := ai.InvocationRequest{InvocationID: "i1", AttemptID: "a1", Messages: []ai.InvocationMessage{
		{Role: ai.RoleAssistant, ToolCalls: calls},
		{Role: ai.RoleTool, ToolResult: &ai.ToolResult{CallID: "call-b", Value: json.RawMessage(`null`)}},
		{Role: ai.RoleTool, ToolResult: &ai.ToolResult{CallID: "call-a", Value: json.RawMessage(`{"ok":true}`)}},
	}}
	result := ai.InvocationResult{
		InvocationID: "i1",
		AttemptID:    "a1",
		Stop:         ai.StopFinal,
		Usage:        ai.Usage{Certainty: ai.UsageUnknown},
	}
	if err := ai.ValidateInvocation(request, result); err != nil {
		t.Fatalf("valid parallel history rejected: %v", err)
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
