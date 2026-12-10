package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/ai"
)

type evaluationCallTrace struct {
	Operation     string `json:"operation,omitempty"`
	Tool          string `json:"tool"`
	ArgumentBytes int    `json:"argument_bytes"`
	ArgumentHash  string `json:"argument_sha256"`
	Shape         string `json:"shape"`
	Seed          int    `json:"seed,omitempty"`
	Code          string `json:"code_structure,omitempty"`
	Valid         bool   `json:"valid"`
}

type evaluationTrace struct {
	Invocation  string                `json:"invocation_id"`
	Attempt     string                `json:"attempt_id"`
	Stop        ai.StopReason         `json:"stop"`
	Error       string                `json:"error_class,omitempty"`
	Calls       []evaluationCallTrace `json:"calls,omitempty"`
	SelectedIDs []string              `json:"selected_ids,omitempty"`
	InputBytes  int                   `json:"semantic_input_bytes"`
	OutputBytes int                   `json:"semantic_output_bytes"`
	ToolResults int                   `json:"context_tool_results"`
	AnswerShape string                `json:"answer_shape"`
}

// Structure only: keep a fixed vocabulary, mask all other words/numbers, and never
// retain literal bodies or comments. This artifact must never be executed as code.
func evaluationCodeStructure(code string) string {
	tokens := regexp.MustCompile(
		"(?s)/\\*.*?\\*/|//[^\\n]*|\"(?:\\\\.|[^\"\\\\])*\"|'(?:\\\\.|[^'\\\\])*'|`[^`]*`|[\\pL\\pN_$]+|[^\\x00-\\x7f]",
	)
	allowed := " const let var return if else for while of in async await function true false null undefined tools invoke discover schema records filter map sort reduce score group id next_seed seed length push "

	return tokens.ReplaceAllStringFunc(code[:min(len(code), 4096)], func(token string) string {
		if strings.Contains(allowed, " "+token+" ") {
			return token
		}

		return "<redacted>"
	})
}

func traceEvaluationCall(call ai.ToolCall) evaluationCallTrace {
	hash := sha256.Sum256(call.Arguments)

	trace := evaluationCallTrace{
		Tool:          "unknown",
		ArgumentBytes: len(call.Arguments),
		ArgumentHash:  hex.EncodeToString(hash[:]),
		Shape:         "invalid_json",
	}

	var fields map[string]json.RawMessage
	if json.Unmarshal(call.Arguments, &fields) == nil && fields != nil {
		trace.Shape = "object_other"
		if len(fields) == 1 && fields["seed"] != nil {
			trace.Shape = "object_seed"
		}

		if len(fields) == 1 && fields["code"] != nil {
			trace.Shape = "object_code"
		}
	}

	switch call.Name {
	case publicReadTool:
		trace.Tool = publicReadTool

		args, err := parsePublicRead(call.Arguments)
		trace.Valid = err == nil
		if trace.Valid {
			trace.Operation = args.Operation
		}
	case recordsToolName:
		trace.Tool = recordsToolName

		seed, err := parseRecordsSeed(call.Arguments)
		trace.Valid = err == nil
		if trace.Valid {
			trace.Seed = seed
		}
	case "codemode":
		trace.Tool = "codemode"

		code, err := parseCode(call.Arguments)
		trace.Valid = err == nil
		if trace.Valid {
			trace.Code = evaluationCodeStructure(code)
		}
	}

	return trace
}

func evaluationSelectedIDs(text string) []string {
	var ids []string
	if len(text) > codeResultLimit || json.Unmarshal([]byte(text), &ids) != nil || len(ids) > 48 {
		return nil
	}

	pattern := regexp.MustCompile(`^s(0[1-9]|1[0-9]|20)-r([0-3][0-9]|4[0-7])$`)
	for _, id := range ids {
		if !pattern.MatchString(id) {
			return nil
		}
	}

	return ids
}

func captureEvaluationTrace(request ai.InvocationRequest, result ai.InvocationResult, failed bool) evaluationTrace {
	trace := evaluationTrace{
		Invocation:  request.InvocationID,
		Attempt:     request.AttemptID,
		Stop:        result.Stop,
		SelectedIDs: evaluationSelectedIDs(contentText(result.Content)),
		InputBytes:  invocationRequestBytes(request),
		OutputBytes: invocationBytes(result),
		AnswerShape: evaluationAnswerShape(contentText(result.Content)),
	}
	for _, msg := range request.Messages {
		if msg.ToolResult != nil {
			trace.ToolResults++
		}
	}

	if failed {
		trace.Error = "provider_or_usage"
	}

	for _, call := range result.ToolCalls {
		trace.Calls = append(trace.Calls, traceEvaluationCall(call))
	}

	return trace
}

func evaluationAnswerShape(text string) string {
	if text == "" {
		return "empty"
	}

	var value any
	if json.Unmarshal([]byte(text), &value) != nil {
		return "non_json"
	}

	switch value.(type) {
	case []any:
		return "array"
	case map[string]any:
		return "object"
	case string:
		return "string"
	default:
		return "scalar"
	}
}

// The synthetic requests contain no credentials; private captures retain exact model
// source for static inspection. Never execute these files or publish them without review.
func writePrivateEvaluation(dir string, request ai.InvocationRequest, result ai.InvocationResult) error {
	// Diagnostic capture must not turn provider continuation into a filesystem log.
	request.Continuation = nil
	result.Continuation = nil
	result.Err = nil
	result.Usage.Raw = nil

	raw, err := json.Marshal(struct {
		Request ai.InvocationRequest
		Result  ai.InvocationResult
	}{request, result})
	if err != nil {
		return errors.New("private evidence encoding failed")
	}

	for _, name := range []string{"OPENAI_API_KEY", "E2B_API_KEY"} {
		if secret := os.Getenv(name); secret != "" && strings.Contains(string(raw), secret) {
			return errors.New("credential detected in private evidence")
		}
	}

	return writeEvaluationFile(filepath.Join(dir, request.InvocationID+".json"), append(raw, '\n'))
}

func TestEvaluationPrivateCapture(t *testing.T) {
	dir := t.TempDir()

	request := ai.InvocationRequest{InvocationID: "capture", AttemptID: "attempt"}
	result := ai.InvocationResult{Content: []ai.ContentBlock{{Text: "synthetic"}}}
	if err := writePrivateEvaluation(dir, request, result); err != nil {
		t.Fatal(err)
	}

	if err := writePrivateEvaluation(dir, request, result); err == nil {
		t.Fatal("private capture overwritten")
	}

	t.Setenv("OPENAI_API_KEY", "private-capture-canary")

	request.InvocationID = "secret"
	result.Content[0].Text = os.Getenv("OPENAI_API_KEY")
	if err := writePrivateEvaluation(dir, request, result); err == nil {
		t.Fatal("credential capture accepted")
	}
}

func TestEvaluationTraceRedaction(t *testing.T) {
	secret := "trace-canary-" + t.Name()
	args, _ := json.Marshal(
		map[string]string{
			"code": "// " + secret + "\nconst " + secret + "='" + secret + "';return tools.invoke('fixture.v1.records',{seed:1});",
		},
	)

	trace := traceEvaluationCall(ai.ToolCall{Name: "codemode", Arguments: args})
	raw, _ := json.Marshal(trace)
	if !trace.Valid || strings.Contains(string(raw), secret) || !strings.Contains(trace.Code, "tools.invoke") {
		t.Fatalf("unsafe or missing trace: %s", raw)
	}

	if evaluationSelectedIDs(`["`+secret+`"]`) != nil {
		t.Fatal("non-fixture answer retained")
	}

	for _, args := range []string{`{"seed":1,"seed":2}`, `{"seed":21}`, `{"seed":"` + secret + `"}`, `null`} {
		trace := traceEvaluationCall(ai.ToolCall{Name: recordsToolName, Arguments: json.RawMessage(args)})
		if trace.Valid {
			t.Fatalf("invalid shape accepted: %s", args)
		}
	}
}

func TestEvaluationNestedTraceChunkBoundaries(t *testing.T) {
	p := &evaluationSandbox{}
	raw := []byte(
		`{"capability":"private-canary","sequence":1,"operation":"invoke","name":"fixture.v1.records","arguments":{"seed":2}}` + "\n",
	)

	pending := p.captureFrames(nil, raw[:25])
	if len(p.drain()) != 0 {
		t.Fatal("partial frame captured")
	}

	pending = p.captureFrames(pending, raw[25:])
	events := p.drain()
	if len(pending) != 0 || len(events) != 2 || events[0].Calls[0].Seed != 2 || events[1].Operation != "invoke" {
		t.Fatal("nested call lost")
	}

	encoded, _ := json.Marshal(events)
	if strings.Contains(string(encoded), "private-canary") {
		t.Fatal("capability retained")
	}
}
