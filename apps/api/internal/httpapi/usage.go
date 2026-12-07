package httpapi

import (
	"context"
	"time"
)

// Usage is the GET /api/usage response body: the caller's Plan and Credit position in
// their current Usage Window. Huma names its OpenAPI schema after this type, so renaming
// it changes the public contract and the generated client.
type Usage struct {
	Plan             string     `json:"plan"             enum:"free,pro"`
	CreditAllowance  int        `json:"creditAllowance"                  doc:"Credits the Plan grants per Usage Window"`
	CreditsRemaining int        `json:"creditsRemaining"                 doc:"Credits left in the current Usage Window"`
	WindowEndsAt     *time.Time `json:"windowEndsAt"                     doc:"When the current Usage Window ends; null when none is active (the next Credit spent starts one)" nullable:"true"`
}

// UsageOutput is the Huma output for GET /api/usage; Body is the JSON response.
type UsageOutput struct {
	Body Usage
}

func (s *Server) getUsage(ctx context.Context, _ *struct{}) (*UsageOutput, error) {
	u, err := requestUser(ctx)
	if err != nil {
		return nil, err
	}

	status, err := s.usage.Status(ctx, u)
	if err != nil {
		return nil, err
	}

	return &UsageOutput{Body: Usage{
		Plan:             string(u.Plan),
		CreditAllowance:  status.Allowance,
		CreditsRemaining: status.Remaining,
		WindowEndsAt:     status.WindowEndsAt,
	}}, nil
}
