package agent

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/sandboxtest"
)

//go:embed testdata/evaluation-ground-truth-v1.json
var evaluationGroundTruth []byte

//go:embed testdata/ah44-diagnostic-replay-v1.json
var diagnosticReplayData []byte

func TestEvaluationCorpusGroundTruth(t *testing.T) {
	// Frozen using an independent sort-based Python oracle, not bestFixture or the grader.
	var truth []struct {
		Task  string
		IDs   []string
		Seeds []int
	}
	if err := json.Unmarshal(evaluationGroundTruth, &truth); err != nil {
		t.Fatal(err)
	}

	cases := evaluationCases(t)
	if len(truth) != len(cases) {
		t.Fatal("corpus coverage differs")
	}

	for i, task := range cases {
		ids, seeds := expectedEvaluation(task)
		if truth[i].Task != task.ID || !slices.Equal(ids, truth[i].IDs) || !slices.Equal(seeds, truth[i].Seeds) {
			t.Fatalf("ground truth differs: %s", task.ID)
		}
	}
}

func TestEvaluationGraderNegativeControls(t *testing.T) {
	f := newBoundaryFixture(t)
	f.runs.SetEvaluationTools(true)

	task := evaluationCases(t)[0]
	for _, scenario := range []struct{ name, answer, reason string }{
		{"wrong_answer", `["s01-r00"]`, "wrong_answer"},
		{"missing_reads", "", "missing_or_extra_reads"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			answer := scenario.answer
			if answer == "" {
				ids, _ := expectedEvaluation(task)
				raw, _ := json.Marshal(ids)
				answer = string(raw)
			}

			u, run, key, request := startEvaluation(t, f, task, "direct")
			model := codeInvocation(func(_ context.Context, req ai.InvocationRequest) (ai.InvocationResult, error) {
				return ai.InvocationResult{
					InvocationID: req.InvocationID,
					AttemptID:    req.AttemptID,
					Stop:         ai.StopFinal,
					Usage:        ai.Usage{Certainty: ai.UsageFinal},
					Content:      []ai.ContentBlock{{Text: answer}},
				}, nil
			})

			result, err := f.runs.Execute(t.Context(), u, run.ID, key, request, model)
			if err != nil {
				t.Fatal(err)
			}

			if ok, reason := gradeEvaluation(t.Context(), f, result, task); ok || reason != scenario.reason {
				t.Fatalf("grade=%t reason=%s", ok, reason)
			}
		})
	}
}

// Replay protocol stimuli through the real host bridge/dispatcher and disposable fake
// allocations. No generated source runs on the host and no external service is called.
func TestEvaluationOfflineFailureReplay(t *testing.T) {
	for _, scenario := range []struct{ name, operation, errorName, stage string }{
		{"sandbox", "", "", "sandbox"},
		{"bridge", "invalid", "", "bridge"},
		{"runtime", "error", "TypeError", "runtime"},
		{"syntax", "error", "SyntaxError", "runtime"},
		{"success", "return", "", ""},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			f := newBoundaryFixture(t)

			fake := &sandboxtest.Fake{}
			observed := &evaluationSandbox{Provider: fake}
			if scenario.stage == "sandbox" {
				fake.CreateErr = func() error { return &sandbox.ProviderError{Op: "create", Class: "refused", Definite: true} }
			}

			sb, err := sandbox.NewService(
				f.pool,
				observed,
				sandbox.Config{TemplateID: "test", ConfigVersion: "e2b-restricted-v1", Env: "replay"},
				slog.New(slog.DiscardHandler),
			)
			if err != nil {
				t.Fatal(err)
			}

			f.runs.SetCodeSandbox(sb)

			fake.OnExec = func(ctx context.Context, _ string, spec sandbox.ExecSpec) (sandbox.ExecResult, error) {
				_, encoded, ok := strings.Cut(spec.Command, `Buffer.from("`)
				if !ok {
					t.Fatal("missing bootstrap")
				}

				encoded, _, _ = strings.Cut(encoded, `","base64")`)

				script, err := base64.StdEncoding.DecodeString(encoded)
				if err != nil {
					t.Fatal(err)
				}

				settings, _, _ := bytes.Cut(script, []byte(";\n"))

				var config struct{ Capability string }
				if json.Unmarshal(bytes.TrimPrefix(settings, []byte("const settings=")), &config) != nil {
					t.Fatal("invalid settings")
				}

				frame := codeFrame{
					Capability: config.Capability,
					Sequence:   1,
					Operation:  scenario.operation,
					Name:       scenario.errorName,
				}
				if scenario.operation == "return" {
					frame.Value = json.RawMessage(`1`)
				}

				raw, _ := json.Marshal(frame)

				_, exchangeErr := spec.Exchange(ctx, sandbox.Stdout, append(raw, '\n'))
				if exchangeErr != nil {
					// Real adapters reduce callback errors; provenance must survive that reduction.
					return sandbox.ExecResult{}, errors.New("provider discarded callback detail")
				}

				return sandbox.ExecResult{Outcome: sandbox.OutcomeCompleted}, nil
			}
			u, run, inv, attempt, call := recordCode(t, f, "return 1")
			t.Cleanup(func() { _ = sb.ReleaseRun(context.Background(), run.ID) })

			_, err = f.runs.DispatchTool(t.Context(), u, run.ID, inv, attempt, call)

			var detail *codeFailure
			if scenario.stage == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.As(err, &detail) || detail.Stage != scenario.stage {
				t.Fatalf("wanted %s, got %v", scenario.stage, err)
			}

			if len(observed.drain()) == 0 {
				t.Fatal("sandbox instrumentation lost events")
			}

			if scenario.stage != "" {
				f.runs.SetEvaluationTools(true)

				task := evaluationCases(t)[0]
				u, run, key, request := startEvaluation(t, f, task, "code")

				result, err := f.runs.Execute(t.Context(), u, run.ID, key, request, scriptedEvaluation(task, "code"))
				if err != nil {
					t.Fatal(err)
				}

				var terminal struct{ Reason string }

				_ = json.Unmarshal(result.TerminalResult, &terminal)
				if !strings.HasPrefix(terminal.Reason, "code_"+scenario.stage+"_") {
					t.Fatalf("lost terminal provenance: %s", result.TerminalResult)
				}
			}
		})
	}
}
