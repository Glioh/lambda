package agent

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/ai"
)

//go:embed testdata/ah44-stronger-replay-v1.json
var strongerReplayData []byte

func strongerReplays(t *testing.T) []diagnosticReplay {
	t.Helper()

	var fixture struct{ Observations []diagnosticReplay }
	if json.Unmarshal(strongerReplayData, &fixture) != nil || len(fixture.Observations) != 38 {
		t.Fatal("stronger replay coverage changed")
	}

	return fixture.Observations
}

func TestPublicBenchmarkFindResultCanBeRead(t *testing.T) {
	raw, err := dispatchPublicRead(t.Context(), []byte(`{"operation":"find"}`))
	if err != nil {
		t.Fatal(err)
	}

	var found struct{ Paths []string }
	if json.Unmarshal(raw, &found) != nil || len(found.Paths) != 1 {
		t.Fatal("find did not return one path")
	}

	args := publicAnswer(publicReadArguments{Operation: "cat", File: found.Paths[0]})

	content, err := dispatchPublicRead(t.Context(), args)
	if err != nil {
		t.Fatalf("cat rejected the exact find result: %v", err)
	}

	var file struct{ Content string }
	if json.Unmarshal(content, &file) != nil || file.Content != publicStudents {
		t.Fatal("cat returned different student data")
	}
}

// Frozen direct responses exercise the actual dispatcher and grader without a model.
func TestStrongerCapturedDirectReplay(t *testing.T) {
	assertCapturedOriginalDirectReplay(t, strongerReplays(t))
}

func assertCapturedOriginalDirectReplay(t *testing.T, replays []diagnosticReplay) {
	t.Helper()

	for _, replay := range replays {
		if replay.Arm != "direct" || strings.HasPrefix(replay.Task, "bfcl-") {
			continue
		}

		t.Run(replay.Task, func(t *testing.T) {
			f := newBoundaryFixture(t)
			f.runs.SetEvaluationTools(true)

			var task evaluationCase

			for _, candidate := range evaluationCases(t) {
				if candidate.ID == replay.Task {
					task = candidate
				}
			}

			u, run, key, request := startEvaluation(t, f, task, "direct")
			index := 0
			model := codeInvocation(func(_ context.Context, req ai.InvocationRequest) (ai.InvocationResult, error) {
				if index >= len(replay.Invocations) {
					return ai.InvocationResult{}, errors.New("unexpected replay invocation")
				}

				inv := replay.Invocations[index]
				index++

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

			ok, reason := gradeEvaluation(t.Context(), f, result, task)
			if ok != replay.Success || reason != replay.Failure || index != len(replay.Invocations) {
				t.Fatalf("replay diverged: success=%t reason=%s calls=%d", ok, reason, index)
			}
		})
	}
}

// Parse only: captured generated code is never executed on the host.
func TestStrongerCapturedSyntaxAndArguments(t *testing.T) {
	for _, replay := range strongerReplays(t) {
		if replay.Arm != "code" {
			continue
		}

		t.Run(replay.Task, func(t *testing.T) {
			calls := replay.Invocations[0].Calls
			if strings.HasPrefix(replay.Task, "fanout-") && len(calls) != 3 {
				t.Fatal("captured multi-parent misuse changed")
			}

			for _, call := range calls {
				code, err := parseCode(call.Arguments)
				if err != nil {
					t.Fatal(err)
				}

				cmd := exec.CommandContext(t.Context(), "node", "--check", "--input-type=commonjs", "-")
				cmd.Stdin = strings.NewReader("async function body(tools) {\n" + code + "\n}\n")

				parseErr := cmd.Run()
				if (parseErr != nil) != (replay.Task == "bfcl-ro-code-search") {
					t.Fatal("syntax classification changed")
				}
			}
		})
	}

	for _, args := range []string{
		`{"operation":"cat","file":"./student_record.txt"}`,
		`{"entity":"cities","filters":{"name":"Crescent Hollow"},"fields":["zipcode"]}`,
	} {
		if _, err := parsePublicRead([]byte(args)); err == nil {
			t.Fatal("captured invalid public arguments admitted")
		}
	}
}
