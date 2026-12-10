package agent

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/ai"
)

//go:embed testdata/interface-model-evaluation-v1.json
var interfaceEvaluationManifest []byte

//go:embed testdata/ah44-interface-replay-v1.json
var interfaceReplayData []byte

func interfaceReplays(t *testing.T) []diagnosticReplay {
	t.Helper()

	var fixture struct{ Observations []diagnosticReplay }
	if json.Unmarshal(interfaceReplayData, &fixture) != nil || len(fixture.Observations) != 38 {
		t.Fatal("interface replay coverage changed")
	}

	return fixture.Observations
}

func TestInterfaceCapturedDirectReplay(t *testing.T) {
	assertCapturedOriginalDirectReplay(t, interfaceReplays(t))
}

// Parse only; the captured body is never executed on the host.
func TestInterfaceCapturedPublicFailures(t *testing.T) {
	for _, replay := range interfaceReplays(t) {
		if replay.Task == "bfcl-ro-code-search" && replay.Arm == "code" {
			code, err := parseCode(replay.Invocations[0].Calls[0].Arguments)
			if err != nil {
				t.Fatal(err)
			}

			check := func(body string) bool {
				cmd := exec.CommandContext(t.Context(), "node", "--check", "--input-type=commonjs", "-")
				cmd.Stdin = strings.NewReader("async function body(tools) {\n" + body + "\n}\n")

				return cmd.Run() == nil
			}
			if check(code) {
				t.Fatal("captured TypeScript parsed as JavaScript")
			}

			withoutTypes := strings.ReplaceAll(
				strings.Replace(code, "type Extract = (line: string) => string;", "", 1),
				": Extract",
				"",
			)
			if !check(withoutTypes) {
				t.Fatal("minimal TypeScript removal did not parse")
			}
		}

		if replay.Task == "bfcl-ro-student-stats" && replay.Arm == "direct" {
			answer := replay.Invocations[len(replay.Invocations)-1].Content
			if publicAnswerMatches(publicCases()[1], answer) ||
				!publicAnswerMatches(publicCases()[1], string(publicCases()[1].Answer)) {
				t.Fatal("public statistics grading failed its negative/positive control")
			}
		}
	}
}

func assertInterfaceManifest(t *testing.T) {
	t.Helper()

	var spec struct {
		ID           string `json:"evaluation_id"`
		Model        string `json:"model"`
		Aggregate    int64  `json:"aggregate_model_cap_micro_usd"`
		Prior        int64  `json:"prior_model_cost_upper_micro_usd"`
		History      int64  `json:"historical_sandbox_reserve_micro_usd"`
		Creates      int    `json:"max_vm_creates"`
		Calls        int    `json:"max_provider_calls"`
		PriorReport  string `json:"prior_report_sha256"`
		BaseManifest string `json:"base_manifest_sha256"`
	}

	baseHash := sha256.Sum256(strongerEvaluationManifest)
	if json.Unmarshal(interfaceEvaluationManifest, &spec) != nil || spec.ID != "ah44-interface-public-v1" ||
		spec.Model != strongerEvaluationModel ||
		spec.Aggregate != 20_000_000 ||
		spec.Prior != 378_714 ||
		spec.History != 9_018_600 ||
		spec.Creates != 20 ||
		spec.Calls != 152 ||
		spec.PriorReport != "eeaca4acf38a39533a890485042866c1a7facd0fd4ee4fd589900534ecd1c7b8" ||
		spec.BaseManifest != hex.EncodeToString(baseHash[:]) {
		t.Fatal("interface-round manifest differs from bounded continuation")
	}
}

func verifyInterfacePriorEvidence(t *testing.T, root string) {
	t.Helper()

	//nolint:gosec // Fixed report path under the git-verified repository root, never model input.
	raw, err := os.ReadFile(
		filepath.Join(
			root,
			"docs",
			"research",
			"raw",
			"ah44-stronger-evaluation",
			"ah44-stronger-public-v1.report.json",
		),
	)

	hash := sha256.Sum256(raw)

	var report strongerEvaluationReport
	if err != nil ||
		hex.EncodeToString(hash[:]) != "eeaca4acf38a39533a890485042866c1a7facd0fd4ee4fd589900534ecd1c7b8" ||
		json.Unmarshal(raw, &report) != nil ||
		report.Halted ||
		report.OutstandingModelLiability != 0 ||
		report.ConfirmedModelUpperMicroUSD != 378_714 ||
		report.VMs != 20 ||
		len(report.Observations) != 38 {
		t.Fatal("prior aggregate exposure unavailable or changed")
	}
}

func TestInterfaceEvaluationAggregateBudget(t *testing.T) {
	assertInterfaceManifest(t)

	budget := &evaluationBudget{confirmedSpent: 378_714}
	budget.outstanding = 20_000_000 - 378_714 - 2_103_344 + 1
	meter := &measuredEvaluationModel{budget: budget, meterPolicy: strongerMeterPolicy()}
	// No model is configured: a broken guard would panic instead of blocking I/O.
	if _, err := meter.Invoke(t.Context(), ai.InvocationRequest{}); err == nil || !budget.halted || budget.calls != 0 {
		t.Fatal("aggregate budget did not block admission")
	}
}
