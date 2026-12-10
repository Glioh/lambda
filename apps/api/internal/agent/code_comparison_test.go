package agent

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/e2b"
)

//go:embed testdata/code-tasks-v1.json
var codeTaskFixtures []byte

// These are deterministic executor controls, not an inference-quality evaluation.
// No model is invoked, and model usage/cost is unknown rather than inferred from scripts.
//
//nolint:nestif // Keep the paired arms together so fixture and comparison settings cannot drift.
func TestCodePairedLive(t *testing.T) {
	if os.Getenv("LAMBDA_E2B_CODE_SMOKE") != "1" {
		t.Skip("authorized E2B Code Mode opt-in required")
	}

	f := newBoundaryFixture(t)

	provider, err := e2b.New(e2b.Options{APIKey: os.Getenv("E2B_API_KEY")})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(provider.CloseIdleConnections)

	sb, err := sandbox.NewService(
		f.pool,
		provider,
		sandbox.Config{
			TemplateID:    "rki5dems9wqfm4r03t7g",
			ConfigVersion: "e2b-restricted-v1",
			Env:           "code-paired-" + uuid.NewString(),
			MaxLifetime:   30 * time.Second,
		},
		slog.New(slog.DiscardHandler),
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		if err := sb.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	f.runs.SetCodeSandbox(sb)

	var tasks []struct {
		ID   string   `json:"id"`
		Keys []string `json:"keys"`
		Code string   `json:"code"`
		Want []string `json:"want"`
	}
	if err := json.Unmarshal(codeTaskFixtures, &tasks); err != nil {
		t.Fatal(err)
	}

	hash := sha256.Sum256(codeTaskFixtures)

	for repeat := range 3 {
		for taskIndex, task := range tasks {
			t.Run(task.ID+"-"+string(rune('1'+repeat)), func(t *testing.T) {
				var durations [2]int64

				for order := range 2 {
					arm := (order + repeat + taskIndex) % 2
					start := time.Now()

					var got []string

					if arm == 0 {
						u, run, _, _, _ := f.start(t, "direct-"+uuid.NewString())
						inv, attempt := uuid.New(), uuid.New()

						calls := make([]ai.ToolCall, 0, len(task.Keys))
						for _, key := range task.Keys {
							args, _ := json.Marshal(map[string]string{"key": key})
							calls = append(
								calls,
								ai.ToolCall{ID: uuid.NewString(), Name: mockToolName, Arguments: args},
							)
						}

						req := ai.InvocationRequest{InvocationID: inv.String(), AttemptID: attempt.String()}
						result := ai.InvocationResult{
							InvocationID: inv.String(),
							AttemptID:    attempt.String(),
							Stop:         ai.StopToolCalls,
							Usage:        ai.Usage{Certainty: ai.UsageFinal},
							ToolCalls:    calls,
						}
						if _, err := f.runs.RecordAttempt(
							t.Context(),
							u,
							run.ID,
							inv,
							attempt,
							2,
							req,
							result,
							nil,
						); err != nil {
							t.Fatal(err)
						}

						for _, call := range calls {
							r, err := f.runs.DispatchTool(t.Context(), u, run.ID, inv, attempt, call)
							if err != nil {
								t.Fatal(err)
							}

							got = append(got, r.Resource.Value)
						}
					} else {
						u, run, inv, attempt, call := recordCode(t, f, task.Code)

						r, err := f.runs.DispatchTool(t.Context(), u, run.ID, inv, attempt, call)
						if err != nil {
							t.Fatal(err)
						}

						var result struct {
							Value []string `json:"value"`
						}
						if json.Unmarshal(r.Value, &result) != nil {
							t.Fatal("invalid selected output")
						}

						got = result.Value
					}

					durations[arm] = time.Since(start).Microseconds()
					if !reflect.DeepEqual(got, task.Want) {
						t.Fatalf("arm=%d got=%v want=%v", arm, got, task.Want)
					}
				}

				t.Logf(
					`paired: {"task":%q,"repeat":%d,"fixture_sha256":%q,"direct_us":%d,"code_us":%d,"direct_success":true,"code_success":true,"direct_tool_calls":%d,"nested_tool_calls":%d,"model_calls":null,"model_tokens":null,"billed_cost":null}`,
					task.ID,
					repeat+1,
					hex.EncodeToString(hash[:]),
					durations[0],
					durations[1],
					len(task.Keys),
					len(task.Keys),
				)
			})
		}
	}
}
