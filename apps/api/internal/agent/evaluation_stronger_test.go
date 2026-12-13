package agent

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	openaiadapter "github.com/Glioh/lambda/apps/api/internal/ai/openai"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/e2b"
)

//go:embed testdata/stronger-model-evaluation-v1.json
var strongerEvaluationManifest []byte

const (
	strongerEvaluationID    = "ah44-stronger-public-v1"
	strongerEvaluationModel = "gpt-4.1-2025-04-14"
)

func strongerMeterPolicy() *evaluationMeterPolicy {
	return &evaluationMeterPolicy{
		maxCalls: 152, ceiling: 20_000_000, reserve: 2_103_344, inputLimit: 1_047_576,
		inputPrice: 2, outputPrice: 8, denominator: 1, reuseConfirmed: true,
	}
}

func assertStrongerManifest(t *testing.T) {
	t.Helper()

	var spec struct {
		ID            string `json:"evaluation_id"`
		Model         string `json:"model"`
		Endpoint      string `json:"endpoint"`
		Calls         int    `json:"max_provider_calls"`
		Output        int    `json:"max_output_tokens"`
		Context       int64  `json:"model_context_tokens"`
		InputPrice    int64  `json:"input_usd_per_million"`
		OutputPrice   int64  `json:"output_usd_per_million"`
		Cap           int64  `json:"model_spend_cap_micro_usd"`
		Reserve       int64  `json:"per_call_reserve_micro_usd"`
		OriginalHash  string `json:"original_manifest_sha256"`
		OriginalPairs int    `json:"original_pairs"`
		PublicPairs   int    `json:"public_derived_pairs"`
		VMs           int64  `json:"max_vm_creates"`
		Seconds       int64  `json:"max_vm_seconds"`
		Rate          int64  `json:"sandbox_rate_reserve_micro_usd_per_second"`
		History       int64  `json:"historical_sandbox_reserve_micro_usd"`
		SandboxCap    int64  `json:"cumulative_sandbox_cap_micro_usd"`
		Retries       int    `json:"automatic_retries"`
		Production    bool   `json:"production_code_mode_enabled"`
		Ratified      bool   `json:"thresholds_ratified"`
	}

	hash := sha256.Sum256(evaluationManifest)

	if json.Unmarshal(strongerEvaluationManifest, &spec) != nil {
		t.Fatal("invalid stronger manifest JSON")
	}

	validIdentity := spec.ID == strongerEvaluationID && spec.Model == strongerEvaluationModel &&
		spec.Endpoint == openaiadapter.BaseURL
	if !validIdentity || spec.Calls != 152 ||
		spec.Output != 1024 ||
		spec.Context != 1_047_576 ||
		spec.InputPrice != 2 ||
		spec.OutputPrice != 8 ||
		spec.Cap != 20_000_000 ||
		spec.Reserve != 2_103_344 ||
		spec.OriginalHash != hex.EncodeToString(hash[:]) ||
		spec.OriginalPairs != 15 ||
		spec.PublicPairs != 4 ||
		spec.VMs != 20 ||
		spec.Seconds != 30 ||
		spec.Rate != 31 ||
		spec.History != 9_000_000 ||
		spec.SandboxCap != 10_000_000 ||
		spec.History+spec.VMs*spec.Seconds*spec.Rate > spec.SandboxCap ||
		spec.Retries != 0 ||
		spec.Production ||
		spec.Ratified {
		t.Fatal("stronger evaluation manifest differs from the bounded authorization")
	}
}

func TestStrongerEvaluationMeterReservations(t *testing.T) {
	assertStrongerManifest(t)

	budget := &evaluationBudget{}
	calls := 0
	model := codeInvocation(func(_ context.Context, req ai.InvocationRequest) (ai.InvocationResult, error) {
		calls++

		return ai.InvocationResult{
			InvocationID: req.InvocationID, AttemptID: req.AttemptID, Stop: ai.StopFinal,
			Usage: ai.Usage{Certainty: ai.UsageFinal, Input: 100, Output: 20},
		}, nil
	})

	meter := &measuredEvaluationModel{
		model:       model,
		budget:      budget,
		arm:         "direct",
		allFinal:    true,
		meterPolicy: strongerMeterPolicy(),
	}
	req := ai.InvocationRequest{InvocationID: "i", AttemptID: "a"}
	for range 10 {
		if _, err := meter.Invoke(t.Context(), req); err != nil {
			t.Fatal(err)
		}
	}

	if budget.confirmedSpent != 3600 || meter.estimatedMicroUSD != 3600 || calls != 10 {
		t.Fatal("confirmed usage did not bound/release the call hold")
	}

	budget.confirmedSpent = 20_000_000 - 2_103_344 + 1

	if _, err := meter.Invoke(t.Context(), req); err == nil || calls != 10 {
		t.Fatal("unfunded worst-case liability dispatched")
	}

	budget = &evaluationBudget{}
	unknown := codeInvocation(func(_ context.Context, req ai.InvocationRequest) (ai.InvocationResult, error) {
		calls++

		return ai.InvocationResult{
			InvocationID: req.InvocationID,
			AttemptID:    req.AttemptID,
			Stop:         ai.StopFinal,
			Usage:        ai.Usage{Certainty: ai.UsageUnknown},
		}, nil
	})
	meter = &measuredEvaluationModel{model: unknown, budget: budget, arm: "code", meterPolicy: strongerMeterPolicy()}

	_, _ = meter.Invoke(t.Context(), req)
	_, _ = meter.Invoke(t.Context(), req)
	if !budget.halted || calls != 11 || budget.reserved != 2_103_344 {
		t.Fatal("uncertain charge was reused or retried")
	}

	budget = &evaluationBudget{}

	meter = &measuredEvaluationModel{
		model:       model,
		budget:      budget,
		arm:         "direct",
		allFinal:    true,
		meterPolicy: strongerMeterPolicy(),
		privateDir:  t.TempDir(),
	}
	if _, err := meter.Invoke(t.Context(), req); err != nil {
		t.Fatal(err)
	}

	if _, err := meter.Invoke(
		t.Context(),
		req,
	); err == nil || !budget.halted || meter.allFinal ||
		budget.outstanding == 0 {
		t.Fatal("capture failure lost uncertain liability")
	}
}

func TestEvaluationEvenPairMedian(t *testing.T) {
	rows := []evaluationObservation{
		{Task: "a", Arm: "direct", Success: true, Calls: 4},
		{Task: "a", Arm: "code", Success: true, Calls: 2},
		{Task: "b", Arm: "direct", Success: true, Calls: 2},
		{Task: "b", Arm: "code", Success: true, Calls: 2},
	}

	summary := summarizeEvaluation(rows)
	if summary.MedianCallReduction == nil || *summary.MedianCallReduction != 0.25 {
		t.Fatal("even sample median selected the upper middle value")
	}
}

type strongerEvaluationReport struct {
	PriorModelUpperMicroUSD     int64                    `json:"prior_model_cost_upper_micro_usd,omitempty"`
	Commit                      string                   `json:"commit"`
	Manifest                    string                   `json:"manifest_sha256"`
	PublicSource                string                   `json:"public_source_sha256"`
	Model                       string                   `json:"model"`
	Calls                       int                      `json:"provider_calls"`
	ConfirmedModelUpperMicroUSD int64                    `json:"confirmed_model_cost_upper_micro_usd"`
	OutstandingModelLiability   int64                    `json:"outstanding_model_liability_micro_usd"`
	PerCallHold                 int64                    `json:"per_call_hold_micro_usd"`
	Halted                      bool                     `json:"halted"`
	StopReason                  string                   `json:"stop_reason,omitempty"`
	ThresholdsRatified          bool                     `json:"thresholds_ratified"`
	VMs                         int                      `json:"vm_create_attempts"`
	SandboxComputeReserved      int64                    `json:"sandbox_compute_reserved_micro_usd"`
	HistoricalSandboxReserved   int64                    `json:"historical_sandbox_reserved_micro_usd"`
	SandboxBilled               *int64                   `json:"sandbox_billed_micro_usd"`
	PreflightControl            string                   `json:"preflight_control"`
	ControlSandboxEvents        []evaluationSandboxEvent `json:"control_sandbox_events"`
	Original                    evaluationSummary        `json:"original_corpus_summary"`
	Public                      evaluationSummary        `json:"bfcl_derived_summary"`
	Observations                []evaluationObservation  `json:"observations"`
}

func evaluationGit(t *testing.T, args ...string) string {
	t.Helper()
	//nolint:gosec // Test-owned fixed git read commands; never model input.
	out, err := exec.CommandContext(t.Context(), "git", args...).Output()
	if err != nil {
		t.Fatal("cannot verify frozen evaluation source")
	}

	return strings.TrimSpace(string(out))
}

func strongerObservation(
	taskID, arm, prompt string,
	run Run,
	meter *measuredEvaluationModel,
	started time.Time,
	success bool,
	failure string,
) evaluationObservation {
	var terminal struct {
		Content string `json:"content"`
		Reason  string `json:"reason"`
	}

	_ = json.Unmarshal(run.TerminalResult, &terminal)
	answerHash := sha256.Sum256([]byte(terminal.Content))
	promptHash := sha256.Sum256([]byte(prompt))

	row := evaluationObservation{
		Task:          taskID,
		Arm:           arm,
		RunID:         run.ID.String(),
		PromptHash:    hex.EncodeToString(promptHash[:]),
		RequestHashes: meter.requestHashes,
		Success:       success,
		Status:        run.Status,
		Calls:         meter.calls,
		Input:         meter.input,
		Output:        meter.output,
		UsageFinal:    meter.allFinal,
		LatencyMS:     time.Since(started).Milliseconds(),
		AnswerHash:    hex.EncodeToString(answerHash[:]),
		Failure:       failure,
		FailureReason: terminal.Reason,
		Trace:         meter.traces,
	}
	if meter.allFinal {
		row.EstimatedCost = &meter.estimatedMicroUSD
	}

	if arm == "direct" {
		row.SandboxCost = new(int64)
	}

	return row
}

// TestStrongerAgentEvaluation is one create-only suite, including its live control.
// Never set its opt-in on a normal test command or automatically retry a stopped claim.
func TestStrongerAgentEvaluation(t *testing.T) {
	if os.Getenv("LAMBDA_AGENT_STRONGER_EVAL") != "1" {
		t.Skip("separate bounded stronger-model suite opt-in required")
	}

	runStrongerAgentEvaluation(t, false)
}

func TestCodeInterfaceAgentEvaluation(t *testing.T) {
	if os.Getenv("LAMBDA_AGENT_INTERFACE_EVAL") != "1" {
		t.Skip("separate one-shot interface correction suite opt-in required")
	}

	runStrongerAgentEvaluation(t, true)
}

// liveEvaluationRound is one bounded, create-only paid collection over the original
// corpus (repeated originalRounds times) followed by optional public-derived pairs.
type liveEvaluationRound struct {
	id, outputDirectory string
	manifest            []byte
	historicalSandbox   int64
	priorModelCost      int64
	policy              *evaluationMeterPolicy
	maxCreates          int
	originalRounds      int
	publicPairs         bool
}

func runStrongerAgentEvaluation(t *testing.T, interfaceRound bool) {
	t.Helper()

	assertStrongerManifest(t)

	round := liveEvaluationRound{
		id:                strongerEvaluationID,
		outputDirectory:   "ah44-stronger-evaluation",
		manifest:          strongerEvaluationManifest,
		historicalSandbox: 9_000_000,
		policy:            strongerMeterPolicy(),
		maxCreates:        20,
		originalRounds:    1,
		publicPairs:       true,
	}

	if interfaceRound {
		assertInterfaceManifest(t)

		round.manifest = interfaceEvaluationManifest
		round.id = "ah44-interface-public-v1"
		round.outputDirectory = "ah44-interface-evaluation"
		round.historicalSandbox += 18_600
		round.priorModelCost = 378_714
	}

	runLiveEvaluation(t, round, func(root string) {
		if interfaceRound {
			verifyInterfacePriorEvidence(t, root)
		}
	})
}

//nolint:gocyclo,cyclop,funlen,maintidx // One linear, fail-closed paid collection.
func runLiveEvaluation(t *testing.T, round liveEvaluationRound, verifyPrior func(root string)) {
	t.Helper()

	manifest, evaluationID, outputDirectory := round.manifest, round.id, round.outputDirectory
	historicalSandbox, priorModelCost, policy := round.historicalSandbox, round.priorModelCost, round.policy

	manifestHash := sha256.Sum256(manifest)
	commit := evaluationGit(t, "rev-parse", "HEAD")
	if commit != os.Getenv("LAMBDA_AGENT_EVAL_COMMIT") ||
		hex.EncodeToString(manifestHash[:]) != os.Getenv("LAMBDA_AGENT_EVAL_MANIFEST_SHA256") {
		t.Fatal("candidate/manifest differ from the recorded authorization")
	}

	if evaluationGit(
		t,
		"status",
		"--porcelain",
		"--untracked-files=all",
		"--",
		":(top)apps/api/internal",
		":(top)apps/api/migrations",
		":(top)apps/api/go.mod",
		":(top)apps/api/go.sum",
	) != "" {
		t.Fatal("candidate source is not frozen")
	}

	if os.Getenv("OPENAI_API_KEY") == "" || os.Getenv("E2B_API_KEY") == "" {
		t.Fatal("configured model and sandbox credentials required")
	}

	root := evaluationGit(t, "rev-parse", "--show-toplevel")
	verifyPrior(root)

	privateDir := os.Getenv("LAMBDA_AGENT_EVAL_PRIVATE_DIR")
	relative, err := filepath.Rel(root, privateDir)
	if !filepath.IsAbs(privateDir) || err != nil ||
		(relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))) {
		t.Fatal("private capture must be outside the repository")
	}

	dir := filepath.Join(root, "docs", "research", "raw", outputDirectory)
	if err = os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// The claim ID is independent of commit/manifest, preventing a changed candidate from silently rerunning this authorization.
	claim := publicAnswer(map[string]any{
		"evaluation_id":                         evaluationID,
		"commit":                                commit,
		"manifest_sha256":                       hex.EncodeToString(manifestHash[:]),
		"model_cap_micro_usd":                   policy.ceiling,
		"max_vm_creates":                        round.maxCreates,
		"historical_sandbox_reserved_micro_usd": historicalSandbox,
		"prior_model_cost_upper_micro_usd":      priorModelCost,
		"state":                                 "started",
	})
	if err = writeEvaluationFile(
		filepath.Join(dir, evaluationID+".claim.json"),
		append(claim, '\n'),
	); err != nil {
		t.Fatal("suite already claimed; no automatic retry")
	}

	//nolint:gosec // Operator-selected absolute create-only path, verified outside the repository above.
	if err = os.Mkdir(privateDir, 0o700); err != nil {
		t.Fatal("private capture path must be new")
	}

	f := newBoundaryFixture(t)
	f.runs.SetEvaluationTools(true)
	f.runs.SetPublicEvaluationTools(true)

	provider, err := e2b.New(e2b.Options{APIKey: os.Getenv("E2B_API_KEY")})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(provider.CloseIdleConnections)

	environment := "stronger-evaluation-" + uuid.NewString()
	measured := &evaluationSandbox{Provider: provider, maxCreates: round.maxCreates}

	boxes, err := sandbox.NewService(
		f.pool,
		measured,
		sandbox.Config{
			TemplateID:    "rki5dems9wqfm4r03t7g",
			ConfigVersion: "e2b-restricted-v1",
			Env:           environment,
			MaxLifetime:   30 * time.Second,
		},
		slog.New(slog.DiscardHandler),
	)
	if err != nil {
		t.Fatal(err)
	}

	f.runs.SetCodeSandbox(boxes)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		if err := boxes.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})

	client := &http.Client{}
	t.Cleanup(client.CloseIdleConnections)
	model := openaiadapter.NewModel(client, os.Getenv("OPENAI_API_KEY"), openaiadapter.BaseURL, strongerEvaluationModel)
	budget := &evaluationBudget{confirmedSpent: priorModelCost}
	sourceHash := sha256.Sum256(publicBenchmarkSource)

	report := strongerEvaluationReport{
		Commit:                    commit,
		Manifest:                  hex.EncodeToString(manifestHash[:]),
		PublicSource:              hex.EncodeToString(sourceHash[:]),
		Model:                     strongerEvaluationModel,
		PerCallHold:               policy.reserve,
		HistoricalSandboxReserved: historicalSandbox,
		PriorModelUpperMicroUSD:   priorModelCost,
		PreflightControl:          "not_attempted",
	}
	defer func() {
		report.Calls = budget.calls
		report.ConfirmedModelUpperMicroUSD = budget.confirmedSpent
		report.OutstandingModelLiability = budget.outstanding
		report.Halted = budget.halted
		report.StopReason = budget.reason
		report.VMs = measured.creates
		report.SandboxComputeReserved = int64(measured.creates) * 30 * 31

		raw, _ := json.MarshalIndent(report, "", "\t")
		if err := writeEvaluationFile(
			filepath.Join(dir, evaluationID+".report.json"),
			append(raw, '\n'),
		); err != nil {
			t.Error("report persistence failed")
		}

		t.Logf(
			"stronger report calls=%d create_attempts=%d halted=%t model_upper_micro_usd=%d",
			budget.calls,
			measured.creates,
			budget.halted,
			budget.confirmedSpent,
		)
	}()

	clean := func(runID uuid.UUID) bool {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 30*time.Second)
		defer cancel()

		if err := boxes.ReleaseRun(cleanupCtx, runID); err != nil {
			budget.halt("cleanup_unconfirmed")
			return false
		}

		left, err := provider.List(cleanupCtx, map[string]string{sandbox.TagEnv: environment})
		if err != nil || len(left) != 0 {
			budget.halt("listing_unconfirmed")
			return false
		}

		return true
	}
	// One real-runtime control verifies the new public fixture bridge before paid inference.
	control := publicCases()[0]
	u, run, key, request := startPublicEvaluation(t, f, control, "code")

	result, err := f.runs.Execute(t.Context(), u, run.ID, key, request, scriptedPublic(control, "code"))

	ok, reason := gradePublic(t.Context(), f, result, control)
	cleaned := clean(run.ID)
	if err != nil || !ok || !cleaned {
		budget.halt("live_control_failed_" + reason)

		report.PreflightControl = "failed"

		t.Fatal("live runtime control failed; no model call admitted")
	}

	report.PreflightControl = "passed"
	report.ControlSandboxEvents = measured.drain()

	var originalRows, publicRows []evaluationObservation

	originalPairs := round.originalRounds * 15

	pairs := originalPairs
	if round.publicPairs {
		pairs += len(publicCases())
	}

	for index := range pairs {
		for order := range 2 {
			arm := []string{"direct", "code"}[(index+order)%2]
			meter := &measuredEvaluationModel{
				model:       model,
				budget:      budget,
				arm:         arm,
				allFinal:    true,
				privateDir:  privateDir,
				meterPolicy: policy,
			}

			var started time.Time

			var row evaluationObservation

			if index < originalPairs {
				task := evaluationCases(t)[index%15]
				u, run, key, request := startEvaluation(t, f, task, arm)
				started = time.Now()
				result, runErr := f.runs.Execute(t.Context(), u, run.ID, key, request, meter)
				success, failure := gradeEvaluation(t.Context(), f, result, task)

				if runErr != nil {
					budget.halt("execution_unconfirmed")

					success = false
					failure = "execution_error"
				}

				row = strongerObservation(
					task.ID,
					arm,
					evaluationPrompt(task, arm),
					result,
					meter,
					started,
					success,
					failure,
				)
				row.Round = index/15 + 1
				_ = clean(run.ID)
				row.SandboxEvents = measured.drain()
				originalRows = append(originalRows, row)
			} else {
				task := publicCases()[index-originalPairs]
				u, run, key, request := startPublicEvaluation(t, f, task, arm)
				started = time.Now()
				meter.directTools = publicInvocationTools(arm)
				result, runErr := f.runs.Execute(t.Context(), u, run.ID, key, request, meter)
				success, failure := gradePublic(t.Context(), f, result, task)

				if runErr != nil {
					budget.halt("execution_unconfirmed")

					success = false
					failure = "execution_error"
				}

				row = strongerObservation(
					task.ID,
					arm,
					publicPrompt(task, arm),
					result,
					meter,
					started,
					success,
					failure,
				)
				_ = clean(run.ID)
				row.SandboxEvents = measured.drain()
				publicRows = append(publicRows, row)
			}

			report.Observations = append(report.Observations, row)
			t.Logf(
				"task=%s arm=%s success=%t calls=%d reason=%s",
				row.Task,
				row.Arm,
				row.Success,
				row.Calls,
				row.Failure,
			)

			if budget.halted {
				break
			}
		}

		if budget.halted {
			break
		}
	}

	report.Original = summarizeEvaluation(originalRows)
	report.Public = summarizeEvaluation(publicRows)

	if budget.halted {
		t.Fatal("suite stopped; preserve evidence and do not retry")
	}

	if len(report.Observations) != 2*pairs {
		t.Fatal(errors.New("incomplete suite"))
	}
}
