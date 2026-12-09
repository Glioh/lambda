package mockllm

import (
	"context"

	"github.com/Glioh/lambda/apps/api/internal/ai"
)

// Semantic returns one configured, complete result without making a network request.
type Semantic struct {
	Result ai.InvocationResult
	Err    error
}

var _ ai.InvocationModel = Semantic{}

// Invoke echoes Lambda's stable logical and attempt identities into its result.
func (m Semantic) Invoke(ctx context.Context, request ai.InvocationRequest) (ai.InvocationResult, error) {
	if err := ctx.Err(); err != nil {
		return ai.InvocationResult{
			InvocationID: request.InvocationID,
			AttemptID:    request.AttemptID,
			Stop:         ai.StopCancelled,
			Usage:        ai.Usage{Certainty: ai.UsageUnknown},
			Err:          err,
			Cancelled:    true,
		}, err
	}

	result := m.Result

	result.InvocationID = request.InvocationID
	result.AttemptID = request.AttemptID
	if m.Err != nil {
		result.Err = m.Err
		result.Stop = ai.StopFailed
		result.Usage.Certainty = ai.UsageUnknown
	}

	return result, result.Err
}
