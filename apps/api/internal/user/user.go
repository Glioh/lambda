// Package user owns Lambda's canonical User identity and Plan. A User is Lambda's own
// identity (a UUID); the WorkOS user ID only maps an authenticated caller to it.
package user

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/auth"
	"github.com/Glioh/lambda/apps/api/internal/user/internal/userdb"
)

// Plan is the entitlement level a User holds. It determines their Credit Allowance.
type Plan string

// Plans. The values are stored in the users.plan column and returned by the API, so
// they must match the plan enum in the migrations.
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

// IdentityDirectory records the Lambda User UUID as the WorkOS user's external_id.
// LinkExternalID succeeds when the WorkOS user already holds userID, and returns an
// *auth.ExternalIDConflictError when WorkOS holds or reserves a different value; any
// other error is transient.
type IdentityDirectory interface {
	LinkExternalID(ctx context.Context, workosUserID string, userID uuid.UUID) error
}

// externalIDSyncTimeout bounds how long a request waits for WorkOS before it carries on
// without the sync.
const externalIDSyncTimeout = 3 * time.Second

// Service provisions Users and keeps their WorkOS external_id in sync. It is safe for
// concurrent use.
type Service struct {
	queries   *userdb.Queries
	directory IdentityDirectory
	logger    *slog.Logger
}

// NewService returns a Service that stores Users in pool, links them in directory
// (WorkOS in production), and reports external_id sync failures to logger.
func NewService(pool *pgxpool.Pool, directory IdentityDirectory, logger *slog.Logger) *Service {
	return &Service{queries: userdb.New(pool), directory: directory, logger: logger}
}

// Provision returns the User for an authenticated WorkOS user, creating a Free User the
// first time that WorkOS user is seen. Concurrent first calls create exactly one User.
// Until the User's UUID is recorded as the WorkOS external_id, each call also attempts
// that sync; its failure never fails Provision. Synced Users and Users in conflict cost
// one read, no write, and no WorkOS call.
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

	u := User{ID: row.ID, WorkOSUserID: row.WorkosUserID, Plan: Plan(row.Plan)}
	if !row.WorkosExternalIDSyncedAt.Valid && !row.WorkosExternalIDConflict.Valid {
		s.syncExternalID(ctx, u)
	}

	return u, nil
}

// syncExternalID writes u.ID to the WorkOS user's external_id and records the outcome.
// It runs after the User row is committed and outside any transaction. Transient
// failures leave the row pending so the next request retries; a conflict is recorded so
// it is never retried.
func (s *Service) syncExternalID(ctx context.Context, u User) {
	linkCtx, cancel := context.WithTimeout(ctx, externalIDSyncTimeout)
	err := s.directory.LinkExternalID(linkCtx, u.WorkOSUserID, u.ID)

	cancel()

	if conflict, ok := errors.AsType[*auth.ExternalIDConflictError](err); ok {
		s.logger.ErrorContext(
			ctx,
			"WorkOS external_id conflicts with the Lambda User; sync stopped",
			"user_id",
			u.ID,
			"workos_user_id",
			u.WorkOSUserID,
			"workos_external_id",
			conflict.ExternalID,
		)

		err = s.queries.RecordWorkOSExternalIDConflict(
			ctx,
			userdb.RecordWorkOSExternalIDConflictParams{
				ID: u.ID, ExternalID: conflict.ExternalID,
			},
		)
		if err != nil {
			s.logger.WarnContext(ctx, "Recording the WorkOS external_id conflict failed",
				"user_id", u.ID, "workos_user_id", u.WorkOSUserID, "error", err)
		}

		return
	}

	if err != nil {
		s.logger.WarnContext(ctx, "WorkOS external_id sync failed; retrying on the next request",
			"user_id", u.ID, "workos_user_id", u.WorkOSUserID, "error", err)

		return
	}

	if err := s.queries.MarkWorkOSExternalIDSynced(ctx, u.ID); err != nil {
		s.logger.WarnContext(ctx, "Recording the WorkOS external_id sync failed",
			"user_id", u.ID, "workos_user_id", u.WorkOSUserID, "error", err)
	}
}
