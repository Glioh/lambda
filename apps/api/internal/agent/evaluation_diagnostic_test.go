package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os/exec"
	"strings"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/sandboxtest"
)

type diagnosticReplay struct {
	Task        string `json:"task"`
	Arm         string `json:"arm"`
	Success     bool   `json:"success"`
	Status      string `json:"status"`
	Failure     string `json:"failure"`
	Reason      string `json:"reason"`
	Invocations []struct {
		Stop    ai.StopReason `json:"stop"`
		Content string        `json:"content"`
		Calls   []struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"calls"`
		Input           int64 `json:"input"`
		Output          int64 `json:"output"`
		ContextDatasets []struct {
			Seed    int    `json:"seed"`
			Records int    `json:"records"`
			Hash    string `json:"sha256"`
		} `json:"context_datasets"`
	} `json:"invocations"`
	Frames []struct {
		Operation string          `json:"operation"`
		Name      string          `json:"name"`
		Seed      int             `json:"seed"`
		Value     json.RawMessage `json:"value"`
	} `json:"frames"`
}

func diagnosticReplays(t *testing.T) []diagnosticReplay {
	t.Helper()

	var fixture struct {
		Observations []diagnosticReplay `json:"observations"`
	}
	if err := json.Unmarshal(diagnosticReplayData, &fixture); err != nil {
		t.Fatal(err)
	}

	if len(fixture.Observations) != 30 {
		t.Fatal("diagnostic replay coverage changed")
	}

	return fixture.Observations
}

// Real service/dispatcher/grader, frozen model responses and synthetic guest frames.
// This never evaluates generated source, contacts a model or allocates a real VM.
func TestEvaluationDiagnosticCapturedReplay(t *testing.T) {
	for _, replay := range diagnosticReplays(t) {
		t.Run(replay.Task+"/"+replay.Arm, func(t *testing.T) {
			f := newBoundaryFixture(t)
			f.runs.SetEvaluationTools(true)

			fake := &sandboxtest.Fake{}

			sb, err := sandbox.NewService(
				f.pool,
				fake,
				sandbox.Config{TemplateID: "test", ConfigVersion: "e2b-restricted-v1", Env: "diagnostic-replay"},
				slog.New(slog.DiscardHandler),
			)
			if err != nil {
				t.Fatal(err)
			}

			f.runs.SetCodeSandbox(sb)

			fake.OnExec = func(ctx context.Context, _ string, spec sandbox.ExecSpec) (sandbox.ExecResult, error) {
				capability := diagnosticCapability(t, spec.Command)

				for i, frame := range replay.Frames {
					if frame.Operation == "stderr" {
						_, err := spec.Exchange(ctx, sandbox.Stderr, []byte("reconstructed runtime diagnostic"))
						return sandbox.ExecResult{}, err
					}

					value := codeFrame{
						Capability: capability,
						Sequence:   i + 1,
						Operation:  frame.Operation,
						Name:       frame.Name,
					}
					if frame.Operation == "invoke" {
						value.Name = recordsToolName
						value.Arguments, _ = json.Marshal(map[string]int{"seed": frame.Seed})
					}

					if frame.Operation == "return" {
						value.Value = frame.Value
					}

					raw, _ := json.Marshal(value)
					if _, err := spec.Exchange(ctx, sandbox.Stdout, append(raw, '\n')); err != nil {
						return sandbox.ExecResult{}, err
					}
				}

				return sandbox.ExecResult{Outcome: sandbox.OutcomeCompleted}, nil
			}

			var task evaluationCase

			for _, candidate := range evaluationCases(t) {
				if candidate.ID == replay.Task {
					task = candidate
				}
			}

			u, run, key, request := startEvaluation(t, f, task, replay.Arm)
			t.Cleanup(func() { _ = sb.ReleaseRun(context.Background(), run.ID) })

			index := 0
			model := codeInvocation(func(_ context.Context, req ai.InvocationRequest) (ai.InvocationResult, error) {
				if index >= len(replay.Invocations) {
					return ai.InvocationResult{}, errors.New("unexpected replay model call")
				}

				inv := replay.Invocations[index]
				index++
				datasets := 0

				for _, message := range req.Messages {
					if message.ToolResult == nil {
						continue
					}

					var value struct {
						Seed    int              `json:"seed"`
						Records []map[string]any `json:"records"`
					}
					if json.Unmarshal(message.ToolResult.Value, &value) != nil || value.Records == nil {
						continue
					}

					if datasets >= len(inv.ContextDatasets) {
						t.Fatal("extra context dataset")
					}

					want := inv.ContextDatasets[datasets]

					raw, _ := json.Marshal(value.Records)
					hash := sha256.Sum256(raw)
					if value.Seed != want.Seed || len(value.Records) != want.Records ||
						hex.EncodeToString(hash[:]) != want.Hash {
						t.Fatal("context dataset changed")
					}

					datasets++
				}

				if datasets != len(inv.ContextDatasets) {
					t.Fatal("context dataset omitted")
				}

				result := ai.InvocationResult{
					InvocationID: req.InvocationID,
					AttemptID:    req.AttemptID,
					Stop:         inv.Stop,
					Usage:        ai.Usage{Certainty: ai.UsageFinal, Input: inv.Input, Output: inv.Output},
				}
				if inv.Content != "" {
					result.Content = []ai.ContentBlock{{Text: inv.Content}}
				}

				for i, call := range inv.Calls {
					result.ToolCalls = append(
						result.ToolCalls,
						ai.ToolCall{
							ID:        req.InvocationID + string(rune('a'+i)),
							Name:      call.Name,
							Arguments: call.Arguments,
						},
					)
				}

				return result, nil
			})

			result, err := f.runs.Execute(t.Context(), u, run.ID, key, request, model)
			if err != nil {
				t.Fatal(err)
			}

			ok, failure := gradeEvaluation(t.Context(), f, result, task)

			var terminal struct{ Reason string }

			_ = json.Unmarshal(result.TerminalResult, &terminal)

			wantReason := replay.Reason
			switch replay.Task + "/" + replay.Arm {
			case "chain-07/code", "chain-08/code", "chain-09/code":
				wantReason = "code_bridge_post_return_activity"
			case "filter-05/code":
				wantReason = "code_bridge_stderr_after_return"
			}

			if index != len(replay.Invocations) || ok != replay.Success || failure != replay.Failure ||
				result.Status != replay.Status ||
				terminal.Reason != wantReason {
				t.Fatalf(
					"replay diverged: calls=%d status=%s success=%t failure=%s reason=%s",
					index,
					result.Status,
					ok,
					failure,
					terminal.Reason,
				)
			}
		})
	}
}

func diagnosticCapability(t *testing.T, command string) string {
	t.Helper()

	_, encoded, ok := strings.Cut(command, `Buffer.from("`)
	if !ok {
		t.Fatal("bootstrap missing")
	}

	encoded, _, _ = strings.Cut(encoded, `","base64")`)

	script, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}

	settings, _, _ := bytes.Cut(script, []byte(";\n"))

	var config struct{ Capability string }
	if json.Unmarshal(bytes.TrimPrefix(settings, []byte("const settings=")), &config) != nil ||
		config.Capability == "" {
		t.Fatal("settings missing")
	}

	return config.Capability
}

// --check parses only; generated source is never run on the host. The guest uses Node
// 20.9.0; local Node 24 confirms these grammar errors, not guest runtime behavior.
func TestEvaluationDiagnosticSyntaxIsolation(t *testing.T) {
	for _, replay := range diagnosticReplays(t) {
		if replay.Arm != "code" {
			continue
		}

		t.Run(replay.Task, func(t *testing.T) {
			code, err := parseCode(replay.Invocations[0].Calls[0].Arguments)
			if err != nil {
				t.Fatal(err)
			}

			check := func(body string) bool {
				cmd := exec.CommandContext(t.Context(), "node", "--check", "--input-type=commonjs", "-")
				cmd.Stdin = strings.NewReader("async function diagnosticBody(tools) {\n" + body + "\n}\n")

				return cmd.Run() == nil
			}
			wantSyntaxError := replay.Reason == "code_runtime_SyntaxError"
			if check(code) == wantSyntaxError {
				t.Fatal("captured syntax classification differs")
			}

			if !wantSyntaxError {
				return
			}

			fixed := strings.Replace(code, "} const highestIds", "}; const highestIds", 1)
			if strings.HasPrefix(code, "async () =>") {
				fixed = "return (" + strings.TrimSuffix(code, "()") + ")();"
			}

			if !check(fixed) {
				t.Fatal("minimal grammar correction did not parse")
			}
		})
	}
}
