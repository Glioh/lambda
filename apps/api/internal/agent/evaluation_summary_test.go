package agent

import (
	"slices"
	"testing"
)

type evaluationSummary struct {
	EquivalentWork       equivalentEvaluationWork `json:"equivalent_successful_work"`
	CompletePairs        int                      `json:"complete_pairs"`
	SuccessfulPairs      int                      `json:"successful_pairs"`
	DirectSuccess        int                      `json:"direct_success"`
	CodeSuccess          int                      `json:"code_success"`
	MedianCallReduction  *float64                 `json:"median_call_reduction_on_successful_pairs"`
	DirectP50MS          int64                    `json:"direct_p50_ms"`
	DirectP95MS          int64                    `json:"direct_p95_ms"`
	CodeP50MS            int64                    `json:"code_p50_ms"`
	CodeP95MS            int64                    `json:"code_p95_ms"`
	DirectCostPerSuccess *int64                   `json:"direct_estimated_micro_usd_per_success"`
	CodeCostPerSuccess   *int64                   `json:"code_estimated_micro_usd_per_success"`
	LossUpper            float64                  `json:"one_sided_95_success_loss_upper"`
	Failures             map[string]int           `json:"failures"`
}

type evaluationWork struct {
	Calls       int    `json:"model_calls"`
	Input       int64  `json:"input_tokens"`
	Output      int64  `json:"output_tokens"`
	LatencyMS   int64  `json:"total_latency_ms"`
	ModelCost   *int64 `json:"model_estimated_micro_usd"`
	SandboxCost *int64 `json:"sandbox_billed_micro_usd"`
}

type equivalentEvaluationWork struct {
	Pairs  int            `json:"pairs"`
	Direct evaluationWork `json:"direct"`
	Code   evaluationWork `json:"code"`
}

func addEvaluationWork(work *evaluationWork, row evaluationObservation, first bool) {
	work.Calls += row.Calls
	work.Input += row.Input
	work.Output += row.Output
	work.LatencyMS += row.LatencyMS
	addKnown := func(total **int64, value *int64) {
		if first && value != nil {
			*total = new(int64)
		}

		if value == nil {
			*total = nil
		} else if *total != nil {
			**total += *value
		}
	}
	addKnown(&work.ModelCost, row.EstimatedCost)
	addKnown(&work.SandboxCost, row.SandboxCost)
}

//nolint:nestif // Collect each arm independently so an unknown cost never becomes zero.
func summarizeEvaluation(rows []evaluationObservation) evaluationSummary {
	summary := evaluationSummary{Failures: map[string]int{}}

	var (
		directTimes, codeTimes []int64
		directCost, codeCost   int64
	)

	directKnown, codeKnown := true, true

	for _, r := range rows {
		if r.Arm == "direct" {
			directTimes = append(directTimes, r.LatencyMS)
			if r.Success {
				summary.DirectSuccess++
			}

			if r.EstimatedCost != nil {
				directCost += *r.EstimatedCost
			} else {
				directKnown = false
			}
		} else {
			codeTimes = append(codeTimes, r.LatencyMS)
			if r.Success {
				summary.CodeSuccess++
			}

			if r.EstimatedCost != nil {
				codeCost += *r.EstimatedCost
			} else {
				codeKnown = false
			}
		}

		if !r.Success {
			summary.Failures[r.Failure]++
		}
	}

	var reductions []float64

	losses := 0

	for i := 0; i+1 < len(rows); i += 2 {
		a, b := rows[i], rows[i+1]
		if a.Task != b.Task || a.Arm == b.Arm {
			continue
		}

		if a.Arm == "code" {
			a, b = b, a
		}

		summary.CompletePairs++

		if a.Success && !b.Success {
			losses++
		}

		if a.Success && b.Success && a.Calls > 0 {
			first := summary.EquivalentWork.Pairs == 0
			addEvaluationWork(&summary.EquivalentWork.Direct, a, first)
			addEvaluationWork(&summary.EquivalentWork.Code, b, first)
			summary.EquivalentWork.Pairs++
			summary.SuccessfulPairs++

			reductions = append(reductions, float64(a.Calls-b.Calls)/float64(a.Calls))
		}
	}

	summary.LossUpper = evaluationLossUpper(losses, summary.CompletePairs)
	percentile := func(values []int64, p int) int64 {
		if len(values) == 0 {
			return 0
		}

		slices.Sort(values)

		return values[(p*len(values)+99)/100-1]
	}
	summary.DirectP50MS = percentile(directTimes, 50)
	summary.DirectP95MS = percentile(directTimes, 95)
	summary.CodeP50MS = percentile(codeTimes, 50)
	summary.CodeP95MS = percentile(codeTimes, 95)

	if len(reductions) > 0 {
		slices.Sort(reductions)

		median := reductions[len(reductions)/2]
		if len(reductions)%2 == 0 {
			median = (median + reductions[len(reductions)/2-1]) / 2
		}

		summary.MedianCallReduction = &median
	}

	if directKnown && summary.DirectSuccess > 0 {
		cost := (directCost + int64(summary.DirectSuccess) - 1) / int64(summary.DirectSuccess)
		summary.DirectCostPerSuccess = &cost
	}

	if codeKnown && summary.CodeSuccess > 0 {
		cost := (codeCost + int64(summary.CodeSuccess) - 1) / int64(summary.CodeSuccess)
		summary.CodeCostPerSuccess = &cost
	}

	return summary
}

func TestEvaluationSummaryPreservesFailuresAndUnknownCost(t *testing.T) {
	cost := int64(10)
	rows := []evaluationObservation{
		{Task: "a", Arm: "direct", Success: true, Calls: 4, LatencyMS: 100, EstimatedCost: &cost},
		{Task: "a", Arm: "code", Success: true, Calls: 2, LatencyMS: 200, EstimatedCost: &cost},
		{Task: "b", Arm: "code", Success: false, Calls: 1, LatencyMS: 300, Failure: "unknown_usage"},
		{Task: "b", Arm: "direct", Success: true, Calls: 2, LatencyMS: 50, EstimatedCost: &cost},
	}

	s := summarizeEvaluation(rows)
	if s.CompletePairs != 2 || s.SuccessfulPairs != 1 || s.DirectSuccess != 2 || s.CodeSuccess != 1 ||
		s.MedianCallReduction == nil ||
		*s.MedianCallReduction != .5 ||
		s.CodeCostPerSuccess != nil ||
		s.DirectCostPerSuccess == nil ||
		*s.DirectCostPerSuccess != 10 ||
		s.EquivalentWork.Pairs != 1 || s.EquivalentWork.Direct.Calls != 4 || s.EquivalentWork.Code.Calls != 2 ||
		s.EquivalentWork.Code.SandboxCost != nil || s.EquivalentWork.Code.ModelCost == nil || *s.EquivalentWork.Code.ModelCost != 10 ||
		s.Failures["unknown_usage"] != 1 ||
		s.LossUpper < .9 {
		t.Fatalf("summary=%+v", s)
	}
}
