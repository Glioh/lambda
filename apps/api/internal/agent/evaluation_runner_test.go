package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	openaiadapter "github.com/Glioh/lambda/apps/api/internal/ai/openai"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/e2b"
)

const (
	evalCallReserveMicroUSD int64 = 20276
	evalBudgetMicroUSD      int64 = 3_000_000
	evalMaxProviderCalls          = 120
	evalModel                     = "gpt-4o-mini-2024-07-18"
)

func assertEvaluationManifest(t *testing.T) {
	t.Helper()

	var spec struct {
		Model       string           `json:"model"`
		Endpoint    string           `json:"endpoint"`
		Calls       int              `json:"max_provider_calls"`
		Output      int              `json:"max_output_tokens"`
		InputPrice  float64          `json:"input_usd_per_million"`
		OutputPrice float64          `json:"output_usd_per_million"`
		Budget      float64          `json:"budget_usd"`
		Config      string           `json:"configuration"`
		Cases       []evaluationCase `json:"cases"`
	}
	if json.Unmarshal(evaluationManifest, &spec) != nil || spec.Model != evalModel ||
		spec.Endpoint != openaiadapter.BaseURL ||
		spec.Calls != evalMaxProviderCalls ||
		spec.Output != maxOutputTokens ||
		spec.InputPrice != .15 ||
		spec.OutputPrice != .6 ||
		spec.Budget != 3 ||
		spec.Config != evaluationConfig ||
		len(spec.Cases) != 15 {
		t.Fatal("manifest differs from the implemented evaluation envelope")
	}
}

type evaluationBudget struct {
	calls          int
	reserved       int64
	halted         bool
	reason         string
	confirmedSpent int64
	outstanding    int64
}

// The original pilot retains its conservative non-released reservations. A separate
// manifest may reuse a hold only after complete usage has bounded the actual charge.
type evaluationMeterPolicy struct {
	maxCalls                             int
	ceiling, reserve, inputLimit         int64
	inputPrice, outputPrice, denominator int64
	reuseConfirmed                       bool
}

func (m *measuredEvaluationModel) policy() evaluationMeterPolicy {
	if m.meterPolicy != nil {
		return *m.meterPolicy
	}

	return evaluationMeterPolicy{
		maxCalls: evalMaxProviderCalls, ceiling: evalBudgetMicroUSD, reserve: evalCallReserveMicroUSD,
		inputLimit: 131072, inputPrice: 15, outputPrice: 60, denominator: 100,
	}
}

func (b *evaluationBudget) halt(reason string) {
	b.halted = true
	if b.reason == "" {
		b.reason = reason
	}
}

type measuredEvaluationModel struct {
	meterPolicy                      *evaluationMeterPolicy
	directTools                      map[string]bool
	model                            ai.InvocationModel
	budget                           *evaluationBudget
	arm                              string
	calls                            int
	input, output, estimatedMicroUSD int64
	allFinal                         bool
	requestHashes                    []string
	traces                           []evaluationTrace
	privateDir                       string
}

func (m *measuredEvaluationModel) Invoke(
	ctx context.Context,
	request ai.InvocationRequest,
) (ai.InvocationResult, error) {
	policy := m.policy()
	if policy.maxCalls < 1 || policy.ceiling < 1 || policy.ceiling > 20_000_000 || policy.reserve < 1 ||
		policy.reserve > policy.ceiling ||
		policy.denominator < 1 ||
		policy.denominator > 1_000_000 ||
		policy.inputPrice < 0 ||
		policy.inputPrice > 1_000_000 ||
		policy.outputPrice < 0 ||
		policy.outputPrice > 1_000_000 ||
		policy.inputLimit < 1 ||
		policy.inputLimit > 1_100_000 {
		m.budget.halt("invalid_meter_policy")

		return ai.InvocationResult{
			InvocationID: request.InvocationID, AttemptID: request.AttemptID, Stop: ai.StopFailed,
			Usage: ai.Usage{Certainty: ai.UsageUnknown},
		}, errors.New("invalid evaluation meter policy")
	}

	exposure := m.budget.reserved
	if policy.reuseConfirmed {
		exposure = m.budget.confirmedSpent + m.budget.outstanding
	}

	if m.budget.halted || m.budget.calls >= policy.maxCalls ||
		exposure+policy.reserve > policy.ceiling {
		m.budget.halt("budget_or_provider_usage")

		return ai.InvocationResult{
			InvocationID: request.InvocationID,
			AttemptID:    request.AttemptID,
			Stop:         ai.StopFailed,
			Usage:        ai.Usage{Certainty: ai.UsageUnknown},
		}, errors.New(
			"evaluation budget stopped",
		)
	}

	tools := make([]ai.ToolDefinition, 0, 1)

	for _, tool := range request.Tools {
		if m.arm == "direct" && ((m.directTools == nil && tool.Name == recordsToolName) || m.directTools[tool.Name]) ||
			m.arm == "code" && tool.Name == "codemode" {
			tools = append(tools, tool)
		}
	}

	request.Tools = tools
	// Match the actual exposed arm: direct reads retain provider parallel calls.
	request.DisableParallelToolCalls = m.arm == "code"
	prepared, _ := json.Marshal(request)
	hash := sha256.Sum256(prepared)
	m.requestHashes = append(m.requestHashes, hex.EncodeToString(hash[:]))

	m.budget.calls++
	m.budget.reserved += policy.reserve
	if policy.reuseConfirmed {
		m.budget.outstanding = policy.reserve
	}

	m.calls++

	result, err := m.model.Invoke(ctx, request)
	if m.privateDir != "" {
		if captureErr := writePrivateEvaluation(m.privateDir, request, result); captureErr != nil {
			m.allFinal = false
			m.budget.halt("private_evidence_unconfirmed")

			return ai.InvocationResult{}, captureErr
		}
	}

	m.traces = append(
		m.traces,
		captureEvaluationTrace(request, result, err != nil || result.Usage.Certainty != ai.UsageFinal),
	)
	if result.Usage.Certainty != ai.UsageFinal || err != nil || result.Usage.Input < 0 || result.Usage.Output < 0 ||
		result.Usage.Input > policy.inputLimit ||
		result.Usage.Output > maxOutputTokens {
		m.allFinal = false
		m.budget.halt("provider_usage_or_execution_unconfirmed")

		result.ToolCalls = nil

		if err == nil {
			err = errors.New("evaluation usage unconfirmed or outside approved limits")
			result.Err = err
			result.Stop = ai.StopFailed
		}

		return result, err
	}

	m.input += result.Usage.Input
	m.output += result.Usage.Output
	cost := (result.Usage.Input*policy.inputPrice + result.Usage.Output*policy.outputPrice + policy.denominator - 1) / policy.denominator

	m.estimatedMicroUSD += cost
	m.budget.confirmedSpent += cost
	if policy.reuseConfirmed {
		m.budget.outstanding = 0
	}

	return result, nil
}

type evaluationObservation struct {
	Task          string                   `json:"task"`
	Round         int                      `json:"round,omitempty"`
	Arm           string                   `json:"arm"`
	RunID         string                   `json:"run_id"`
	PromptHash    string                   `json:"prompt_sha256"`
	RequestHashes []string                 `json:"request_sha256"`
	Success       bool                     `json:"success"`
	Status        string                   `json:"status"`
	Calls         int                      `json:"invocation_attempts"`
	Input         int64                    `json:"input_tokens_observed"`
	Output        int64                    `json:"output_tokens_observed"`
	UsageFinal    bool                     `json:"usage_final"`
	EstimatedCost *int64                   `json:"estimated_micro_usd"`
	LatencyMS     int64                    `json:"latency_ms"`
	AnswerHash    string                   `json:"answer_sha256"`
	Failure       string                   `json:"failure,omitempty"`
	FailureReason string                   `json:"failure_reason,omitempty"`
	Trace         []evaluationTrace        `json:"trace,omitempty"`
	SandboxCost   *int64                   `json:"sandbox_billed_micro_usd"`
	SandboxEvents []evaluationSandboxEvent `json:"sandbox_events,omitempty"`
}

func gradeEvaluation(ctx context.Context, f boundaryFixture, run Run, task evaluationCase) (bool, string) {
	if run.Status != "succeeded" {
		return false, run.Status
	}

	var terminal struct {
		Content string `json:"content"`
	}
	if json.Unmarshal(run.TerminalResult, &terminal) != nil {
		return false, "invalid_terminal"
	}

	text := strings.TrimSpace(terminal.Content)

	var ids []string

	want, seeds := expectedEvaluation(task)
	if !strings.HasPrefix(text, "[") || json.Unmarshal([]byte(text), &ids) != nil || !slices.Equal(ids, want) {
		return false, "wrong_answer"
	}

	rows, err := f.pool.Query(
		ctx,
		`SELECT argument_digest FROM agent_tool_executions WHERE run_id=$1 AND tool_name=$2 AND state='completed'`,
		run.ID,
		recordsToolName,
	)
	if err != nil {
		return false, "execution_records_unavailable"
	}
	defer rows.Close()

	var got []string

	for rows.Next() {
		var hash []byte
		if rows.Scan(&hash) != nil {
			return false, "execution_record_invalid"
		}

		got = append(got, hex.EncodeToString(hash))
	}

	if rows.Err() != nil {
		return false, "execution_records_unavailable"
	}

	expected := make([]string, 0, len(seeds))
	for _, seed := range seeds {
		args, _ := json.Marshal(map[string]int{"seed": seed})

		hash, err := canonicalToolArgumentDigest(ai.ToolCall{ID: "expected", Name: recordsToolName, Arguments: args})
		if err != nil {
			return false, "grader_invalid"
		}

		expected = append(expected, hash)
	}

	slices.Sort(got)
	slices.Sort(expected)

	if !slices.Equal(got, expected) {
		return false, "missing_or_extra_reads"
	}

	return true, ""
}

// One-sided exact binomial upper bound for Code Mode-only failures. Ignoring reverse
// improvements is conservative for the absolute paired success degradation.
func evaluationLossUpper(failures, n int) float64 {
	if n == 0 || failures >= n {
		return 1
	}

	lo, hi := 0.0, 1.0
	for range 60 {
		p := (lo + hi) / 2

		term := math.Pow(1-p, float64(n))
		cdf := term
		for k := range failures {
			term *= float64(n-k) / float64(k+1) * p / (1 - p)
			cdf += term
		}

		if cdf > 0.05 {
			lo = p
		} else {
			hi = p
		}
	}

	return hi
}

func TestEvaluationMeterAndUncertainty(t *testing.T) {
	assertEvaluationManifest(t)

	budget := &evaluationBudget{}
	invocations := 0
	model := codeInvocation(func(_ context.Context, r ai.InvocationRequest) (ai.InvocationResult, error) {
		invocations++

		if len(r.Tools) != 1 || r.Tools[0].Name != recordsToolName {
			t.Error("wrong arm catalog")
		}

		return ai.InvocationResult{
			InvocationID: r.InvocationID,
			AttemptID:    r.AttemptID,
			Stop:         ai.StopFinal,
			Usage:        ai.Usage{Certainty: ai.UsageFinal, Input: 17, Output: 9},
		}, nil
	})

	meter := &measuredEvaluationModel{model: model, budget: budget, arm: "direct", allFinal: true}
	req := ai.InvocationRequest{
		InvocationID: "i",
		AttemptID:    "a",
		Tools:        []ai.ToolDefinition{{Name: recordsToolName}, {Name: "codemode"}},
	}
	if _, err := meter.Invoke(
		t.Context(),
		req,
	); err != nil || meter.estimatedMicroUSD != 8 ||
		budget.reserved != evalCallReserveMicroUSD {
		t.Fatal("cost reservation mismatch")
	}

	budget.calls = evalMaxProviderCalls

	if _, err := meter.Invoke(t.Context(), req); err == nil || invocations != 1 {
		t.Fatal("budget dispatched an extra model request")
	}

	if bound := evaluationLossUpper(0, 15); bound < .18 || bound > .19 {
		t.Fatalf("pilot uncertainty=%f", bound)
	}

	if bound := evaluationLossUpper(0, 60); bound > .05 || bound < .048 {
		t.Fatalf("60-pair uncertainty=%f", bound)
	}

	budget = &evaluationBudget{}

	meter = &measuredEvaluationModel{
		budget:   budget,
		arm:      "code",
		allFinal: true,
		model: codeInvocation(func(_ context.Context, r ai.InvocationRequest) (ai.InvocationResult, error) {
			return ai.InvocationResult{
				InvocationID: r.InvocationID,
				AttemptID:    r.AttemptID,
				Stop:         ai.StopToolCalls,
				ToolCalls:    []ai.ToolCall{{ID: "x", Name: "codemode", Arguments: json.RawMessage(`{}`)}},
				Usage:        ai.Usage{Certainty: ai.UsageUnknown},
			}, nil
		}),
	}
	result, err := meter.Invoke(t.Context(), req)
	if err == nil || !budget.halted || len(result.ToolCalls) != 0 || budget.reserved == 0 {
		t.Fatal("unknown usage was treated as free or executable")
	}
}

// TestAgentModelEvaluation is deliberately a separate paid opt-in. E2B smoke authorization
// never enables it. The manifest hash and clean commit must match the owner's approval.
func TestAgentModelEvaluation(t *testing.T) {
	if os.Getenv("LAMBDA_AGENT_MODEL_EVAL") != "1" {
		t.Skip("paid evaluation requires separately approved manifest/commit and LAMBDA_AGENT_MODEL_EVAL=1")
	}

	assertEvaluationManifest(t)

	hash := sha256.Sum256(evaluationManifest)
	if os.Getenv("LAMBDA_AGENT_EVAL_MANIFEST_SHA256") != hex.EncodeToString(hash[:]) {
		t.Fatal("manifest hash is not the approved manifest")
	}

	git := func(args ...string) string {
		t.Helper()

		//nolint:gosec // Every argument list is a fixed git read below; no guest or model input.
		out, err := exec.CommandContext(t.Context(), "git", args...).Output()
		if err != nil {
			t.Fatal("cannot verify evaluation source commit")
		}

		return strings.TrimSpace(string(out))
	}

	commit := git("rev-parse", "HEAD")
	if commit != os.Getenv("LAMBDA_AGENT_EVAL_COMMIT") {
		t.Fatal("evaluation commit does not match approval")
	}

	if git(
		"status",
		"--porcelain",
		"--untracked-files=all",
		"--",
		":(top)apps/api/internal",
		":(top)apps/api/migrations",
		":(top)apps/api/go.mod",
		":(top)apps/api/go.sum",
	) != "" {
		t.Fatal("evaluation source differs from approved commit")
	}

	if os.Getenv("OPENAI_API_KEY") == "" || os.Getenv("E2B_API_KEY") == "" {
		t.Fatal("configured OpenAI and E2B keys required")
	}

	privateDir := os.Getenv("LAMBDA_AGENT_EVAL_PRIVATE_DIR")
	if privateDir == "" || !filepath.IsAbs(privateDir) {
		t.Fatal("diagnostic evaluation requires an absolute private capture directory outside the repository")
	}

	rootPath := git("rev-parse", "--show-toplevel")
	if rel, err := filepath.Rel(
		rootPath,
		privateDir,
	); err == nil && rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Fatal("private captures must stay outside the repository")
	}

	//nolint:gosec // Operator-owned absolute path, verified outside the repository; create-only.
	if err := os.Mkdir(privateDir, 0o700); err != nil {
		t.Fatal("private directory must be new; no automatic rerun")
	}

	f := newBoundaryFixture(t)
	f.runs.SetEvaluationTools(true)

	provider, err := e2b.New(e2b.Options{APIKey: os.Getenv("E2B_API_KEY")})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(provider.CloseIdleConnections)

	env := "model-evaluation-" + uuid.NewString()
	measuredSandbox := &evaluationSandbox{Provider: provider, maxCreates: 15}

	sb, err := sandbox.NewService(
		f.pool,
		measuredSandbox,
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

	client := &http.Client{}
	t.Cleanup(client.CloseIdleConnections)
	model := openaiadapter.NewModel(client, os.Getenv("OPENAI_API_KEY"), openaiadapter.BaseURL, evalModel)
	root := git("rev-parse", "--show-toplevel")

	dir := filepath.Join(root, "docs", "research", "raw", "ah44-diagnostic-evaluation")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	claimPath := filepath.Join(dir, "pilot-"+commit+"-"+hex.EncodeToString(hash[:])+".claim.json")
	claim, _ := json.Marshal(
		map[string]any{
			"commit":           commit,
			"manifest_sha256":  hex.EncodeToString(hash[:]),
			"state":            "started",
			"budget_micro_usd": evalBudgetMicroUSD,
		},
	)
	if err := writeEvaluationFile(claimPath, append(claim, '\n')); err != nil {
		t.Fatal("pilot was already claimed or cannot be recorded; review before any rerun")
	}

	budget := &evaluationBudget{}
	observations := make([]evaluationObservation, 0, 30)

	for i, task := range evaluationCases(t) {
		for order := range 2 {
			arm := []string{"direct", "code"}[(i+order)%2]
			u, run, key, request := startEvaluation(t, f, task, arm)
			meter := &measuredEvaluationModel{
				model:      model,
				budget:     budget,
				arm:        arm,
				allFinal:   true,
				privateDir: privateDir,
			}
			start := time.Now()

			result, runErr := f.runs.Execute(t.Context(), u, run.ID, key, request, meter)
			success, failure := gradeEvaluation(t.Context(), f, result, task)
			if runErr != nil {
				success = false
				failure = "execution_error"

				budget.halt("execution_error")
			}

			var terminal struct {
				Content string `json:"content"`
				Reason  string `json:"reason"`
			}

			_ = json.Unmarshal(result.TerminalResult, &terminal)
			answerHash := sha256.Sum256([]byte(terminal.Content))
			promptHash := sha256.Sum256([]byte(evaluationPrompt(task, arm)))

			row := evaluationObservation{
				Task:          task.ID,
				Arm:           arm,
				RunID:         run.ID.String(),
				PromptHash:    hex.EncodeToString(promptHash[:]),
				RequestHashes: meter.requestHashes,
				Success:       success,
				Status:        result.Status,
				Calls:         meter.calls,
				Input:         meter.input,
				Output:        meter.output,
				UsageFinal:    meter.allFinal,
				LatencyMS:     time.Since(start).Milliseconds(),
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

			if err := sb.ReleaseRun(t.Context(), run.ID); err != nil {
				budget.halt("cleanup_unconfirmed")
			}

			left, err := provider.List(t.Context(), map[string]string{sandbox.TagEnv: env})
			if err != nil || len(left) != 0 {
				budget.halt("provider_listing_unconfirmed")
			}

			row.SandboxEvents = measuredSandbox.drain()
			observations = append(observations, row)

			if budget.halted {
				break
			}
		}

		if budget.halted {
			break
		}
	}

	summary := summarizeEvaluation(observations)
	report := struct {
		Commit             string                  `json:"commit"`
		Manifest           string                  `json:"manifest_sha256"`
		Reserved           int64                   `json:"reserved_micro_usd"`
		Halted             bool                    `json:"halted"`
		StopReason         string                  `json:"stop_reason,omitempty"`
		ThresholdsRatified bool                    `json:"thresholds_ratified"`
		Summary            evaluationSummary       `json:"summary"`
		Observations       []evaluationObservation `json:"observations"`
	}{commit, hex.EncodeToString(hash[:]), budget.reserved, budget.halted, budget.reason, false, summary, observations}

	raw, err := json.MarshalIndent(report, "", "\t")
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, time.Now().UTC().Format("20060102T150405Z")+"-"+uuid.NewString()+".json")

	if err := writeEvaluationFile(path, append(raw, '\n')); err != nil {
		t.Fatal("could not persist evaluation report")
	}

	t.Logf(
		"evaluation report=%s pairs=%d halted=%t reserved_micro_usd=%d",
		path,
		summary.CompletePairs,
		budget.halted,
		budget.reserved,
	)

	if budget.halted {
		t.Fatal("evaluation stopped: usage, source, cleanup or spend requires review; no automatic rerun")
	}
}

func writeEvaluationFile(path string, raw []byte) error {
	//nolint:gosec // Callers use create-only paths beneath a verified repo root or a test directory.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}

	_, writeErr := file.Write(raw)

	return errors.Join(writeErr, file.Close())
}

func TestEvaluationReportsAndPilotClaimsAreCreateOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pilot.json")
	if err := writeEvaluationFile(path, []byte("first")); err != nil {
		t.Fatal(err)
	}

	if err := writeEvaluationFile(path, []byte("rerun")); err == nil {
		t.Fatal("pilot claim was overwritten")
	}

	//nolint:gosec // Read back the test-created path under t.TempDir.
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "first" {
		t.Fatal("existing report changed")
	}
}
