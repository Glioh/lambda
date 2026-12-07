// Package user owns Lambda's canonical User identity and Plan. A User is Lambda's own
// identity (a UUID); the WorkOS user ID only maps an authenticated caller to it.
package user

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/user/internal/userdb"
)

// Plan is the entitlement level a User holds. It determines their Credit Allowance.
type Plan string

const (
	PlanFree Plan = "free"
	PlanPro  Plan = "pro"
)

// User is a person with a Lambda identity. ID is the ownership key everywhere in Lambda.
type User struct {
	ID           uuid.UUID
	WorkOSUserID string
	Plan         Plan
}

type Service struct {
	queries *userdb.Queries
}

func NewService(pool *pgxpool.Pool) *Service {
	return &Service{queries: userdb.New(pool)}
}

// Provision returns the User for an authenticated WorkOS user, creating a Free User the
// first time that WorkOS user is seen. Concurrent first calls create exactly one User.
// Known Users cost one read and no write.
func (s *Service) Provision(ctx context.Context, workosUserID string) (User, error) {
	if workosUserID == "" {
		return User{}, errors.New("provision user: empty WorkOS user ID")
	}
	row, err := s.queries.GetUserByWorkOSID(ctx, workosUserID)
	if errors.Is(err, pgx.ErrNoRows) {
		row, err = s.queries.InsertUser(ctx, workosUserID)
		if errors.Is(err, pgx.ErrNoRows) {
			// Another request inserted the User between our read and insert.
			row, err = s.queries.GetUserByWorkOSID(ctx, workosUserID)
		}
	}
	if err != nil {
		return User{}, fmt.Errorf("provision user: %w", err)
	}
	return User{ID: row.ID, WorkOSUserID: row.WorkosUserID, Plan: Plan(row.Plan)}, nil
}
