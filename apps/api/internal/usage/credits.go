// Package usage owns Credits: each Plan's Credit Allowance, the Usage Window, and
// Credit accounting.
package usage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/usage/internal/usagedb"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// windowDays is the length of a Usage Window, which starts with the first Credit spent.
const windowDays = 30

// Allowance is the number of Credits a Plan grants per Usage Window.
func Allowance(plan user.Plan) int {
	if plan == user.PlanPro {
		return 100
	}

	return 10
}

// Status is a User's Credit position in their current Usage Window.
type Status struct {
	Allowance int
	Remaining int
	// WindowEndsAt is when the current Usage Window ends; nil when no window is active,
	// in which case the next Credit spent starts one.
	WindowEndsAt *time.Time
}

// Service reads and accounts for Users' Credits in PostgreSQL. It is safe for concurrent
// use.
type Service struct {
	queries *usagedb.Queries
}

// NewService returns a Service that queries pool.
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{queries: usagedb.New(pool)}
}

// Status reports how many Credits u has left in their current Usage Window.
func (s *Service) Status(ctx context.Context, u user.User) (Status, error) {
	status := Status{Allowance: Allowance(u.Plan), Remaining: Allowance(u.Plan)}
	row, err := s.queries.GetActiveCreditUsage(
		ctx,
		usagedb.GetActiveCreditUsageParams{UserID: u.ID, WindowDays: windowDays},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return status, nil
	}

	if err != nil {
		return Status{}, fmt.Errorf("credit status: %w", err)
	}
	// A User whose Plan shrank may have spent more than the new Allowance.
	status.Remaining = max(status.Allowance-int(row.CreditsUsed), 0)
	status.WindowEndsAt = &row.WindowEndsAt

	return status, nil
}
