package mockllm

import (
	"encoding/json"
	"net/http"
)

// ScriptRequest is the part of a Chat Completions request a Script decides on: the messages
// and the function names offered, exactly as the client sent them (provider aliases included).
type ScriptRequest struct {
	Messages []ScriptMessage
	Tools    []string
}

// ScriptMessage is one request message.
type ScriptMessage struct {
	Role       string
	Content    string
	ToolCallID string
	ToolCalls  []ScriptToolCall
}

// ScriptToolCall is one function call, in a request's assistant message or in a Reply.
type ScriptToolCall struct {
	ID        string
	Name      string
	Arguments string
}

// Reply is a scripted streamed response: tool calls (finish_reason "tool_calls") or text
// ("stop"), followed by a usage chunk when the client asked for one.
type Reply struct {
	Text         string
	ToolCalls    []ScriptToolCall
	InputTokens  int64
	OutputTokens int64
}

type scriptedRequest struct {
	Stream        bool `json:"stream"`
	StreamOptions struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
	Messages []struct {
		Role       string `json:"role"`
		Content    string `json:"content"`
		ToolCallID string `json:"tool_call_id"`
		ToolCalls  []struct {
			ID       string `json:"id"`
			Function struct {
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
	} `json:"messages"`
	Tools []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tools"`
}

func parseScript(body []byte) (ScriptRequest, bool, bool, error) {
	var raw scriptedRequest
	if err := json.Unmarshal(body, &raw); err != nil {
		return ScriptRequest{}, false, false, err
	}

	request := ScriptRequest{}

	for _, m := range raw.Messages {
		message := ScriptMessage{Role: m.Role, Content: m.Content, ToolCallID: m.ToolCallID}
		for _, call := range m.ToolCalls {
			message.ToolCalls = append(message.ToolCalls, ScriptToolCall{
				ID: call.ID, Name: call.Function.Name, Arguments: call.Function.Arguments,
			})
		}

		request.Messages = append(request.Messages, message)
	}

	for _, tool := range raw.Tools {
		request.Tools = append(request.Tools, tool.Function.Name)
	}

	return request, raw.Stream, raw.StreamOptions.IncludeUsage, nil
}

// scripted streams a Reply in the OpenAI Chat Completions wire format.
func (s *Server) scripted(w http.ResponseWriter, r *http.Request, body []byte) {
	request, stream, includeUsage, err := parseScript(body)
	if err != nil || !stream {
		writeJSON(w, http.StatusBadRequest, errorBody("scripted replies require a streamed request"))
		return
	}

	reply := s.config.Script(request)

	s.streaming.Add(1)
	s.activeStreams.Add(1)
	defer s.activeStreams.Add(-1)

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)

	if !s.sleep(r, s.config.TTFT, s.config.TTFTJitter) {
		return
	}

	finish := "stop"

	if reply.Text != "" && !s.send(w, r, chunk(map[string]any{"role": "assistant", "content": reply.Text}, nil)) {
		return
	}

	for i, call := range reply.ToolCalls {
		finish = "tool_calls"
		delta := map[string]any{"tool_calls": []any{map[string]any{
			"index": i, "id": call.ID, "type": "function",
			"function": map[string]any{"name": call.Name, "arguments": call.Arguments},
		}}}

		if !s.send(w, r, chunk(delta, nil)) {
			return
		}
	}

	if !s.send(w, r, chunk(map[string]any{}, finish)) {
		return
	}

	if includeUsage && !s.send(w, r, map[string]any{
		"object":  "chat.completion.chunk",
		"choices": []any{},
		"usage":   map[string]int64{"prompt_tokens": reply.InputTokens, "completion_tokens": reply.OutputTokens},
	}) {
		return
	}

	_, _ = w.Write([]byte("data: [DONE]\n\n"))
}
