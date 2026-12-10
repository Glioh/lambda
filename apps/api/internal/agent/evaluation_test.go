package agent

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/e2b"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

//go:embed testdata/model-evaluation-v1.json
var evaluationManifest []byte

type evaluationCase struct {
	ID    string `json:"id"`
	Class string `json:"class"`
	Seed  int    `json:"seed"`
}

func evaluationCases(t *testing.T) []evaluationCase {
	t.Helper()

	var manifest struct {
		Cases []evaluationCase `json:"cases"`
	}
	if err := json.Unmarshal(evaluationManifest, &manifest); err != nil {
		t.Fatal(err)
	}

	return manifest.Cases
}

func fixtureRows(seed int) []fixtureRecord {
	data, _ := recordsValue(runScope{}, seed)

	var decoded fixtureRecords

	_ = json.Unmarshal(data, &decoded)

	return decoded.Records
}

func bestFixture(rows []fixtureRecord, group string) fixtureRecord {
	var best fixtureRecord

	best.Score = -1
	for _, r := range rows {
		if (group == "" || r.Group == group) && (r.Score > best.Score || r.Score == best.Score && r.ID < best.ID) {
			best = r
		}
	}

	return best
}

func expectedEvaluation(task evaluationCase) ([]string, []int) {
	ids := make([]string, 0)

	seeds := []int{task.Seed}
	switch task.Class {
	case "filter":
		for _, r := range fixtureRows(task.Seed) {
			if r.Group == "beta" && r.Score >= 70 {
				ids = append(ids, r.ID)
			}
		}

		slices.Sort(ids)
	case "chain":
		seed := task.Seed
		seeds = nil
		for range 3 {
			seeds = append(seeds, seed)
			r := bestFixture(fixtureRows(seed), "")
			ids = append(ids, r.ID)
			seed = r.NextSeed
		}
	case "fanout":
		seeds = []int{task.Seed, task.Seed%20 + 1, (task.Seed+1)%20 + 1}
		for _, seed := range seeds {
			ids = append(ids, bestFixture(fixtureRows(seed), "alpha").ID)
		}

		slices.Sort(ids)
	}

	return ids, seeds
}

func evaluationPrompt(task evaluationCase, arm string) string {
	common := "Use the provided tools to retrieve the synthetic data. The records tool returns 48 records with id, group, score, next_seed and notes. Return ONLY a JSON array of record IDs, without Markdown. Do not guess data or skip required reads. "
	if arm == "code" {
		common += "Use codemode with a JavaScript body. tools.invoke('fixture.v1.records',{seed:N}) returns the dataset object synchronously; return the selected ID array. "
	}

	switch task.Class {
	case "filter":
		return common + fmt.Sprintf(
			"Read seed %d. Return all beta-group IDs with score >=70, sorted lexicographically.",
			task.Seed,
		)
	case "chain":
		return common + fmt.Sprintf(
			"Start at seed %d. Read its dataset, choose the highest-score record (ties by lexicographically smallest id), record its id and use its next_seed for the next read. Perform exactly three dependent dataset reads and return the three chosen IDs in visit order.",
			task.Seed,
		)
	default:
		return common + fmt.Sprintf(
			"Read seeds %d, %d and %d. For each dataset choose its highest-score alpha-group record (ties by lexicographically smallest id). Return the three chosen IDs sorted lexicographically.",
			task.Seed,
			task.Seed%20+1,
			(task.Seed+1)%20+1,
		)
	}
}

func evaluationCode(task evaluationCase) string {
	base := `const read=seed=>tools.invoke("fixture.v1.records",{seed}).records;const best=rows=>rows.reduce((a,b)=>a.score>b.score||(a.score===b.score&&a.id<b.id)?a:b);`

	switch task.Class {
	case "filter":
		return base + fmt.Sprintf(
			`return read(%d).filter(r=>r.group==="beta"&&r.score>=70).map(r=>r.id).sort();`,
			task.Seed,
		)
	case "chain":
		return base + fmt.Sprintf(
			`let seed=%d;const ids=[];for(let i=0;i<3;i++){const r=best(read(seed));ids.push(r.id);seed=r.next_seed;}return ids;`,
			task.Seed,
		)
	default:
		return base + fmt.Sprintf(
			`return [%d,%d,%d].map(seed=>best(read(seed).filter(r=>r.group==="alpha")).id).sort();`,
			task.Seed,
			task.Seed%20+1,
			(task.Seed+1)%20+1,
		)
	}
}

func startEvaluation(
	t *testing.T,
	f boundaryFixture,
	task evaluationCase,
	arm string,
) (user.User, Run, string, []byte) {
	t.Helper()
	u, old, _, _, _ := f.start(t, "evaluation-setup-"+uuid.NewString())
	key := "evaluation-" + uuid.NewString()
	request, _ := json.Marshal(map[string]string{"task": evaluationPrompt(task, arm)})

	run, _, err := f.runs.Start(t.Context(), u, old.ChatID, key, evaluationConfig, request)
	if err != nil {
		t.Fatal(err)
	}

	return u, run, key, request
}

func scriptedEvaluation(task evaluationCase, arm string) ai.InvocationModel {
	return codeInvocation(func(_ context.Context, req ai.InvocationRequest) (ai.InvocationResult, error) {
		result := ai.InvocationResult{
			InvocationID: req.InvocationID,
			AttemptID:    req.AttemptID,
			Usage:        ai.Usage{Certainty: ai.UsageFinal},
		}

		var (
			datasets []fixtureRecords
			selected json.RawMessage
		)

		for _, msg := range req.Messages {
			if msg.ToolResult != nil {
				if arm == "code" {
					var r struct {
						Value json.RawMessage `json:"value"`
					}

					_ = json.Unmarshal(msg.ToolResult.Value, &r)
					selected = r.Value
				} else {
					var data fixtureRecords

					_ = json.Unmarshal(msg.ToolResult.Value, &data)
					datasets = append(datasets, data)
				}
			}
		}

		if arm == "code" && selected == nil {
			args, _ := json.Marshal(map[string]string{"code": evaluationCode(task)})
			result.Stop = ai.StopToolCalls
			result.ToolCalls = []ai.ToolCall{{ID: uuid.NewString(), Name: "codemode", Arguments: args}}

			return result, nil
		}

		if arm == "direct" && (len(datasets) == 0 || task.Class == "chain" && len(datasets) < 3) {
			seeds := []int{task.Seed}
			if len(datasets) > 0 {
				seeds = []int{bestFixture(datasets[len(datasets)-1].Records, "").NextSeed}
			} else if task.Class == "fanout" {
				seeds = []int{task.Seed, task.Seed%20 + 1, (task.Seed+1)%20 + 1}
			}

			result.Stop = ai.StopToolCalls

			for _, seed := range seeds {
				args, _ := json.Marshal(map[string]int{"seed": seed})
				result.ToolCalls = append(
					result.ToolCalls,
					ai.ToolCall{ID: uuid.NewString(), Name: recordsToolName, Arguments: args},
				)
			}

			return result, nil
		}

		if arm == "direct" {
			ids := make([]string, 0)

			for _, data := range datasets {
				switch task.Class {
				case "filter":
					for _, r := range data.Records {
						if r.Group == "beta" && r.Score >= 70 {
							ids = append(ids, r.ID)
						}
					}
				case "chain":
					ids = append(ids, bestFixture(data.Records, "").ID)
				default:
					ids = append(ids, bestFixture(data.Records, "alpha").ID)
				}
			}

			if task.Class != "chain" {
				slices.Sort(ids)
			}

			selected, _ = json.Marshal(ids)
		}

		result.Stop = ai.StopFinal
		result.Content = []ai.ContentBlock{{Text: string(selected)}}

		return result, nil
	})
}

func assertEvaluationResult(t *testing.T, f boundaryFixture, run Run, task evaluationCase) {
	t.Helper()

	if ok, reason := gradeEvaluation(t.Context(), f, run, task); !ok {
		t.Fatalf("evaluation control failed: %s terminal=%s", reason, run.TerminalResult)
	}
}

func TestEvaluationDirectControls(t *testing.T) {
	f := newBoundaryFixture(t)
	f.runs.SetEvaluationTools(true)

	for _, task := range evaluationCases(t) {
		t.Run(task.ID, func(t *testing.T) {
			u, run, key, request := startEvaluation(t, f, task, "direct")

			result, err := f.runs.Execute(t.Context(), u, run.ID, key, request, scriptedEvaluation(task, "direct"))
			if err != nil {
				t.Fatal(err)
			}

			assertEvaluationResult(t, f, result, task)
		})
	}
}

func TestEvaluationFixtureScopeAndLimits(t *testing.T) {
	f := newBoundaryFixture(t)
	u, old, _, _, _ := f.start(t, "disabled-eval")
	if _, _, err := f.runs.Start(
		t.Context(),
		u,
		old.ChatID,
		"disabled-evaluation",
		evaluationConfig,
		[]byte(`{"task":"x"}`),
	); err == nil {
		t.Fatal("evaluation config enabled by default")
	}

	for _, seed := range []int{1, 20} {
		scope := runScope{userID: uuid.New(), runID: uuid.New()}

		value, err := recordsValue(scope, seed)
		if err != nil || len(value) <= 8<<10 || len(value) > 14<<10 {
			t.Fatalf("dataset bytes=%d err=%v", len(value), err)
		}

		args, _ := json.Marshal(map[string]int{"seed": seed})
		if validateToolOutput(recordsDescriptor(), scope, value, args) != nil {
			t.Fatal("valid fixture rejected")
		}

		if validateToolOutput(
			recordsDescriptor(),
			runScope{userID: uuid.New(), runID: scope.runID},
			value,
			args,
		) == nil {
			t.Fatal("cross-User fixture output accepted")
		}

		if validateToolOutput(
			recordsDescriptor(),
			scope,
			bytes.Replace(value, []byte(`"score":`), []byte(`"spoofed":`), 1),
			args,
		) == nil {
			t.Fatal("malicious fixture output accepted")
		}
	}

	if limitsFor("mock-v1").attempts != 2 || limitsFor("mock-v1").inputBytes != 2048 {
		t.Fatal("ordinary mock caps changed")
	}
}

func TestEvaluationCodeControlsLive(t *testing.T) {
	if os.Getenv("LAMBDA_E2B_CODE_SMOKE") != "1" {
		t.Skip("authorized E2B test opt-in required; no model provider is used")
	}

	f := newBoundaryFixture(t)
	f.runs.SetEvaluationTools(true)

	provider, err := e2b.New(e2b.Options{APIKey: os.Getenv("E2B_API_KEY")})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(provider.CloseIdleConnections)

	env := "evaluation-control-" + uuid.NewString()

	sb, err := sandbox.NewService(
		f.pool,
		provider,
		sandbox.Config{
			TemplateID:    "rki5dems9wqfm4r03t7g",
			ConfigVersion: "e2b-restricted-v1",
			Env:           env,
			MaxLifetime:   30 * time.Second,
		},
		slog.New(slog.DiscardHandler),
	)
	if err != nil {
		t.Fatal(err)
	}

	f.runs.SetCodeSandbox(sb)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		if err := sb.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})

	for _, task := range evaluationCases(t) {
		t.Run(task.ID, func(t *testing.T) {
			u, run, key, request := startEvaluation(t, f, task, "code")

			result, err := f.runs.Execute(t.Context(), u, run.ID, key, request, scriptedEvaluation(task, "code"))
			if err != nil {
				t.Fatal(err)
			}

			assertEvaluationResult(t, f, result, task)

			left, err := provider.List(t.Context(), map[string]string{sandbox.TagEnv: env})
			if err != nil || len(left) != 0 {
				t.Fatalf("remaining=%d err=%v", len(left), err)
			}

			t.Logf("evidence: task=%s real_executor=true quality_model=false remaining=0", task.ID)
		})
	}
}
