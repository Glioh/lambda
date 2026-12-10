package openai_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/ai"
)

func semanticRequest() ai.InvocationRequest {
	return ai.InvocationRequest{
		InvocationID: "inv-1",
		AttemptID:    "attempt-1",
		Deadline:     time.Now().Add(time.Minute),
		MaxTokens:    256,
		Messages:     []ai.InvocationMessage{{Role: ai.RoleUser, Content: "read"}},
		Tools: []ai.ToolDefinition{
			{
				Name:        "mock.v1.read",
				Description: "read",
				Parameters:  json.RawMessage(`{"type":"object","properties":{"key":{"type":"string"}}}`),
			},
		},
	}
}

func TestInvokeSingleToolCallConfiguration(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		t.Run(fmt.Sprint(disabled), func(t *testing.T) {
			model := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]json.RawMessage
				if json.NewDecoder(r.Body).Decode(&body) != nil {
					t.Fatal("invalid request")
				}

				value, present := body["parallel_tool_calls"]
				if disabled && (!present || string(value) != "false") || !disabled && present {
					t.Error("parallel-call configuration did not match semantic request")
				}

				var tools []struct{ Function struct{ Name string } }
				if json.Unmarshal(body["tools"], &tools) != nil || len(tools) != 1 {
					t.Fatal("missing semantic tool")
				}

				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, semanticWire(tools[0].Function.Name))
			}))

			request := semanticRequest()
			request.DisableParallelToolCalls = disabled
			if _, err := model.Invoke(t.Context(), request); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func semanticWire(name string) string {
	event, _ := json.Marshal(
		map[string]any{
			"choices": []any{
				map[string]any{
					"index": 0,
					"delta": map[string]any{
						"tool_calls": []any{
							map[string]any{
								"index":    0,
								"id":       "call-new",
								"type":     "function",
								"function": map[string]string{"name": name, "arguments": `{"key":"alpha"}`},
							},
						},
					},
				},
			},
		},
	)

	return "data: " + string(
		event,
	) + "\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":17,\"completion_tokens\":9}}\n\ndata: [DONE]\n\n"
}

func TestInvokePreservesHistoryAliasesUsageAndExplicitConfiguration(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "environment-key-must-not-be-used")
	t.Setenv("OPENAI_BASE_URL", "http://environment.invalid/")

	var calls atomic.Int32

	model := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)

		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Error("explicit endpoint/auth changed")
		}

		var body struct {
			Model   string `json:"model"`
			Max     int    `json:"max_completion_tokens"`
			Stream  bool   `json:"stream"`
			Options struct {
				Usage bool `json:"include_usage"`
			} `json:"stream_options"`
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
			Messages []map[string]json.RawMessage `json:"messages"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Model != "test-model" || body.Max != 256 ||
			!body.Stream ||
			!body.Options.Usage ||
			len(body.Tools) != 1 {
			t.Fatal("semantic envelope mismatch")
		}

		alias := body.Tools[0].Function.Name
		if strings.Contains(alias, ".") || len(alias) > 64 || !strings.HasPrefix(alias, "lambda_") {
			t.Error("invalid provider alias")
		}

		if len(body.Messages) != 4 || !strings.Contains(string(body.Messages[1]["tool_calls"]), alias) ||
			string(body.Messages[2]["tool_call_id"]) != `"old-call"` {
			t.Error("history pairing lost")
		}

		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, semanticWire(alias))
	}))
	req := semanticRequest()

	req.Messages = append(
		req.Messages,
		ai.InvocationMessage{
			Role: ai.RoleAssistant,
			ToolCalls: []ai.ToolCall{
				{ID: "old-call", Name: "mock.v1.read", Arguments: json.RawMessage(`{"key":"beta"}`)},
			},
		},
		ai.InvocationMessage{
			Role:       ai.RoleTool,
			ToolResult: &ai.ToolResult{CallID: "old-call", Value: json.RawMessage(`{"value":"old"}`)},
		},
		ai.InvocationMessage{Role: ai.RoleUser, Content: "read again"},
	)
	result, err := model.Invoke(t.Context(), req)
	if err != nil || result.Stop != ai.StopToolCalls || len(result.ToolCalls) != 1 ||
		result.ToolCalls[0].Name != "mock.v1.read" ||
		result.ToolCalls[0].ID != "call-new" ||
		result.Usage.Certainty != ai.UsageFinal ||
		result.Usage.Input != 17 ||
		result.Usage.Output != 9 ||
		calls.Load() != 1 {
		t.Fatalf("result=%+v err=%v calls=%d", result, err, calls.Load())
	}
}

func TestInvokeRejectsAmbiguousOrUnboundedRequestsBeforeIO(t *testing.T) {
	var calls atomic.Int32

	model := serve(
		t,
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(500) }),
	)
	for _, name := range []string{"deadline", "continuation", "unpaired", "duplicate_tools", "alias_collision", "large_input", "large_schema", "tokens"} {
		t.Run(name, func(t *testing.T) {
			req := semanticRequest()

			switch name {
			case "deadline":
				req.Deadline = time.Time{}
			case "continuation":
				req.Continuation = &ai.Continuation{Provider: "other"}
			case "unpaired":
				req.Messages = append(
					req.Messages,
					ai.InvocationMessage{
						Role:       ai.RoleTool,
						ToolResult: &ai.ToolResult{CallID: "unknown", Value: json.RawMessage(`{}`)},
					},
				)
			case "duplicate_tools":
				req.Tools = append(req.Tools, req.Tools[0])
			case "alias_collision":
				sum := sha256.Sum256([]byte(req.Tools[0].Name))
				tool := req.Tools[0]
				tool.Name = "lambda_" + hex.EncodeToString(sum[:16])
				req.Tools = append(req.Tools, tool)
			case "large_input":
				req.Messages[0].Content = strings.Repeat("x", 256<<10)
			case "large_schema":
				req.Tools[0].Parameters = json.RawMessage(`{"description":"` + strings.Repeat("x", 8<<10) + `"}`)
			case "tokens":
				req.MaxTokens = 4097
			}

			result, err := model.Invoke(t.Context(), req)
			if err == nil || len(result.ToolCalls) != 0 {
				t.Fatal("invalid request admitted")
			}
		})
	}

	if calls.Load() != 0 {
		t.Fatalf("made %d invalid provider requests", calls.Load())
	}
}

func TestInvokeFailuresDoNotRetryLeakOrDispatchPartialCalls(t *testing.T) {
	for _, name := range []string{"provider_error", "unknown_tool", "partial", "redirect", "oversize"} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32

			model := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)

				switch name {
				case "provider_error":
					w.WriteHeader(500)
					_, _ = io.WriteString(w, `{"error":{"message":"SECRET-CANARY"}}`)
				case "redirect":
					w.Header().Set("Location", "http://mock.test/v1/stolen")
					w.WriteHeader(http.StatusTemporaryRedirect)
				case "oversize":
					_, _ = io.WriteString(w, strings.Repeat("x", (8<<20)+1))
				case "unknown_tool":
					_, _ = io.WriteString(w, semanticWire("forbidden"))
				case "partial":
					_, _ = io.WriteString(w, strings.TrimSuffix(semanticWire("forbidden"), "data: [DONE]\n\n"))
				}
			}))
			result, err := model.Invoke(t.Context(), semanticRequest())
			if err == nil || strings.Contains(err.Error(), "SECRET-CANARY") || len(result.ToolCalls) != 0 ||
				calls.Load() != 1 {
				t.Fatalf("err=%v calls=%d result=%+v", err, calls.Load(), result)
			}
		})
	}
}

func TestInvokeDeadlineCancelsAndClosesProvider(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		closed := make(chan struct{})
		model := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(closed)

			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}))

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		result, err := model.Invoke(ctx, semanticRequest())
		if !errors.Is(err, context.DeadlineExceeded) || !result.Cancelled || len(result.ToolCalls) != 0 {
			t.Fatalf("deadline err=%v result=%+v", err, result)
		}

		<-closed
	})
}
