package agent

import (
	_ "embed"
	"encoding/json"
	"os"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/ai"
)

//go:embed testdata/token-qualification-v1.json
var tokenQualificationManifest []byte

func tokenQualificationPolicy() *evaluationMeterPolicy {
	return &evaluationMeterPolicy{
		maxCalls: 400, ceiling: 1_850_000, reserve: 148_192, inputLimit: 70_000,
		inputPrice: 2, outputPrice: 8, denominator: 1, reuseConfirmed: true,
	}
}

func assertTokenQualificationManifest(t *testing.T) {
	t.Helper()

	var spec struct {
		ID          string `json:"evaluation_id"`
		Model       string `json:"model"`
		InputPrice  int64  `json:"input_usd_per_million"`
		OutputPrice int64  `json:"output_usd_per_million"`
		Cap         int64  `json:"model_spend_cap_micro_usd"`
		Hold        int64  `json:"per_call_hold_micro_usd"`
		Calls       int    `json:"max_provider_calls"`
		Rounds      int    `json:"original_rounds"`
		VMs         int64  `json:"max_vm_creates"`
		Seconds     int64  `json:"max_vm_seconds"`
		Rate        int64  `json:"sandbox_rate_reserve_micro_usd_per_second"`
		Sandbox     int64  `json:"sandbox_compute_reserve_micro_usd"`
		Owner       int64  `json:"owner_budget_micro_usd"`
		Retries     int    `json:"automatic_retries"`
		Production  bool   `json:"production_code_mode_enabled"`
	}

	policy := tokenQualificationPolicy()
	if json.Unmarshal(tokenQualificationManifest, &spec) != nil ||
		spec.ID != "ah44-token-qualification-v1" ||
		spec.Model != strongerEvaluationModel ||
		spec.InputPrice != policy.inputPrice || spec.OutputPrice != policy.outputPrice ||
		spec.Cap != policy.ceiling || spec.Hold != policy.reserve || spec.Calls != policy.maxCalls ||
		spec.Hold != policy.inputLimit*policy.inputPrice+int64(maxOutputTokens)*policy.outputPrice ||
		spec.Rounds != 4 || spec.VMs != 65 || spec.Seconds != 30 || spec.Rate != 31 ||
		spec.Sandbox != spec.VMs*spec.Seconds*spec.Rate ||
		spec.Cap+spec.Sandbox > spec.Owner || spec.Owner != 2_000_000 ||
		spec.Retries != 0 || spec.Production {
		t.Fatal("token qualification manifest differs from the owner's $2 authorization")
	}
	// Every Code arm plus the live control can create at most one VM.
	if spec.VMs != int64(spec.Rounds*15+len(publicCases())+1) {
		t.Fatal("VM ceiling does not match the schedule")
	}
	// The hold must cover the largest request the service can send.
	if int64(limitsFor(evaluationConfig).inputBytes) > policy.inputLimit ||
		int64(limitsFor(publicEvaluationConfig).inputBytes) > policy.inputLimit {
		t.Fatal("per-call hold no longer bounds the serialized input cap")
	}
}

func TestTokenQualificationBudget(t *testing.T) {
	assertTokenQualificationManifest(t)

	budget := &evaluationBudget{confirmedSpent: 1_850_000 - 148_192 + 1}
	meter := &measuredEvaluationModel{budget: budget, meterPolicy: tokenQualificationPolicy()}
	// No model is configured: a broken guard would panic instead of blocking I/O.
	if _, err := meter.Invoke(t.Context(), ai.InvocationRequest{}); err == nil || !budget.halted || budget.calls != 0 {
		t.Fatal("token qualification ceiling did not block admission")
	}
}

// TestCodeModeTokenQualification is one create-only paid suite. Never set its opt-in on
// a normal test command or automatically retry a stopped claim.
func TestCodeModeTokenQualification(t *testing.T) {
	if os.Getenv("LAMBDA_AGENT_TOKEN_EVAL") != "1" {
		t.Skip("separate bounded token qualification opt-in required")
	}

	assertStrongerManifest(t)
	assertTokenQualificationManifest(t)

	runLiveEvaluation(t, liveEvaluationRound{
		id:                "ah44-token-qualification-v1",
		outputDirectory:   "ah44-token-qualification",
		manifest:          tokenQualificationManifest,
		historicalSandbox: 9_037_200,
		policy:            tokenQualificationPolicy(),
		maxCreates:        65,
		originalRounds:    4,
		publicPairs:       true,
	}, func(string) {})
}
