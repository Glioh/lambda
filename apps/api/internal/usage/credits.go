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

const windowDays = 30

// ErrCreditsExhausted reports that the User has no Credits left in their Usage Window.
var ErrCreditsExhausted = errors.New("credits exhausted")

// Allowance is the number of Credits a Plan grants per Usage Window.
func Allowance(plan user.Plan) int {
	if plan == user.PlanPro {
		return 100
	}

	return 10
}

// Status is a User's Credit position in their current Usage Window.
type Status struct {
	Allowance    int
	Remaining    int
	WindowEndsAt *time.Time
}

// Service reads and accounts for Users' Credits in PostgreSQL. It is safe for concurrent
// use.
type Service struct {
	queries *usagedb.Queries
	pool    *pgxpool.Pool
}

// NewService returns a Service that queries pool.
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{queries: usagedb.New(pool), pool: pool}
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

	status.Remaining = max(status.Allowance-int(row.CreditsUsed), 0)
	status.WindowEndsAt = &row.WindowEndsAt

	return status, nil
}

// ChargeTx spends one of the User's Credits inside the caller's transaction, so the
// Credit is spent exactly when the caller's work commits. It returns ErrCreditsExhausted,
// spending nothing, when the Usage Window has no Credits left. Concurrent charges for one
// User wait on each other's row lock, so they can never spend more than the Allowance.
func (s *Service) ChargeTx(ctx context.Context, tx pgx.Tx, u user.User) error {
	_, err := s.queries.WithTx(tx).ChargeCredit(ctx, usagedb.ChargeCreditParams{
		UserID:     u.ID,
		WindowDays: windowDays,
		Allowance:  int64(Allowance(u.Plan)),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrCreditsExhausted
	}

	if err != nil {
		return fmt.Errorf("charge credit: %w", err)
	}

	return nil
}
