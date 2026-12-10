// Package secrets stores per-User credentials under envelope encryption and resolves them
// only for trusted, run-bound callers (ADR 0018). No operation returns a credential except
// Resolve, and its Value redacts itself in every encoding.
package secrets

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/secrets/internal/secretsdb"
)

// Purpose names what a credential is for. The set is closed; each connector owns one.
type Purpose string

// PurposeGitHubMCP is the token the pinned GitHub MCP connector uses.
const PurposeGitHubMCP Purpose = "github_mcp"

// Valid reports whether p is a known purpose.
func (p Purpose) Valid() bool { return p == PurposeGitHubMCP }

var (
	// ErrNotFound means the User has no secret for the purpose.
	ErrNotFound = errors.New("secret not found")
	// ErrInvalid means a purpose or value was rejected.
	ErrInvalid = errors.New("invalid secret")
	// ErrDenied means resolution was refused: the secret is revoked or the grant's run is
	// not a running run of the grant's User.
	ErrDenied = errors.New("secret resolution denied")
	// ErrIntegrity means a stored envelope failed authentication or its KEK is not in the ring.
	ErrIntegrity = errors.New("secret envelope failed integrity check")
)

const putAttempts = 3

// Grant authorizes one resolution. Build it only from persisted run state (User, run) and the
// connector descriptor (purpose), never from model, tool-argument or sandbox input.
type Grant struct {
	UserID  uuid.UUID
	RunID   uuid.UUID
	Purpose Purpose
}

// Metadata describes a secret without its value.
type Metadata struct {
	ID             uuid.UUID
	Purpose        Purpose
	Version        int32
	Revoked        bool
	CreatedAt      time.Time
	UpdatedAt      time.Time
	LastResolvedAt *time.Time
}

// Service owns user_secrets and secret_access_events.
type Service struct {
	pool   *pgxpool.Pool
	q      *secretsdb.Queries
	ring   *Keyring
	logger *slog.Logger
}

// NewService binds the secret store to its key ring.
func NewService(pool *pgxpool.Pool, ring *Keyring, logger *slog.Logger) *Service {
	return &Service{pool: pool, q: secretsdb.New(pool), ring: ring, logger: logger}
}

// ValidValue reports whether value is storable: 1 to MaxValueBytes visible ASCII characters,
// which covers API keys and tokens and keeps them safe in a process environment.
func ValidValue(value string) bool {
	if value == "" || len(value) > MaxValueBytes {
		return false
	}

	for i := range len(value) {
		if value[i] < '!' || value[i] > '~' {
			return false
		}
	}

	return true
}

// Put creates or replaces the User's secret for purpose. A replacement gets a new version and
// DEK and clears a revocation.
func (s *Service) Put(ctx context.Context, userID uuid.UUID, purpose Purpose, value string) (Metadata, error) {
	if userID == uuid.Nil || !purpose.Valid() || !ValidValue(value) {
		return Metadata{}, ErrInvalid
	}

	for range putAttempts {
		m, retry, err := s.put(ctx, userID, purpose, []byte(value))
		if !retry {
			return m, err
		}
	}

	return Metadata{}, errors.New("secret put kept racing a concurrent create")
}

func (s *Service) put(
	ctx context.Context,
	userID uuid.UUID,
	purpose Purpose,
	value []byte,
) (Metadata, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Metadata{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := s.q.WithTx(tx)

	current, err := q.LockSecret(ctx, secretsdb.LockSecretParams{UserID: userID, Purpose: string(purpose)})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Metadata{}, false, fmt.Errorf("lock secret: %w", err)
	}

	var row secretsdb.ReplaceSecretRow

	if errors.Is(err, pgx.ErrNoRows) {
		row, err = s.create(ctx, q, userID, purpose, value)
	} else {
		row, err = s.replace(ctx, q, userID, purpose, current, value)
	}

	if errors.Is(err, errCreateRaced) {
		return Metadata{}, true, nil
	}

	if err != nil {
		return Metadata{}, false, err
	}

	if err := record(ctx, q, userID, row.ID, purpose, "put", "allowed", row.Version, row.KekID, uuid.Nil); err != nil {
		return Metadata{}, false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return Metadata{}, false, err
	}

	return metadata(row.ID, purpose, row.Version, row.RevokedAt, row.CreatedAt, row.UpdatedAt, nil), false, nil
}

// errCreateRaced means a concurrent put created the row first; put retries as a replace.
var errCreateRaced = errors.New("secret created concurrently")

func (s *Service) create(
	ctx context.Context,
	q *secretsdb.Queries,
	userID uuid.UUID,
	purpose Purpose,
	value []byte,
) (secretsdb.ReplaceSecretRow, error) {
	id := uuid.New()

	envelope, err := s.ring.sealValue(binding{userID, id, purpose, 1}, value)
	if err != nil {
		return secretsdb.ReplaceSecretRow{}, err
	}

	inserted, err := q.InsertSecret(ctx, secretsdb.InsertSecretParams{
		ID: id, UserID: userID, Purpose: string(purpose), KekID: s.ring.Active(), Envelope: envelope,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return secretsdb.ReplaceSecretRow{}, errCreateRaced
	}

	if err != nil {
		return secretsdb.ReplaceSecretRow{}, fmt.Errorf("insert secret: %w", err)
	}

	return secretsdb.ReplaceSecretRow(inserted), nil
}

func (s *Service) replace(
	ctx context.Context,
	q *secretsdb.Queries,
	userID uuid.UUID,
	purpose Purpose,
	current secretsdb.LockSecretRow,
	value []byte,
) (secretsdb.ReplaceSecretRow, error) {
	if current.Version == math.MaxInt32 {
		return secretsdb.ReplaceSecretRow{}, ErrInvalid
	}

	version := current.Version + 1

	envelope, err := s.ring.sealValue(binding{userID, current.ID, purpose, version}, value)
	if err != nil {
		return secretsdb.ReplaceSecretRow{}, err
	}

	row, err := q.ReplaceSecret(ctx, secretsdb.ReplaceSecretParams{
		NewVersion: version, KekID: s.ring.Active(), Envelope: envelope,
		ID: current.ID, UserID: userID, OldVersion: current.Version,
	})
	if err != nil {
		return secretsdb.ReplaceSecretRow{}, fmt.Errorf("replace secret: %w", err)
	}

	return row, nil
}

// List returns the User's secret metadata ordered by purpose.
func (s *Service) List(ctx context.Context, userID uuid.UUID) ([]Metadata, error) {
	rows, err := s.q.ListSecrets(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list secrets: %w", err)
	}

	out := make([]Metadata, 0, len(rows))

	for _, r := range rows {
		var last *time.Time
		if r.Resolved {
			last = &r.LastResolvedAt
		}

		out = append(out, metadata(r.ID, Purpose(r.Purpose), r.Version, r.RevokedAt, r.CreatedAt, r.UpdatedAt, last))
	}

	return out, nil
}

// Revoke denies every later resolution until the secret is replaced. Revoking twice is allowed.
func (s *Service) Revoke(ctx context.Context, userID uuid.UUID, purpose Purpose) (Metadata, error) {
	if !purpose.Valid() {
		return Metadata{}, ErrNotFound
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Metadata{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := s.q.WithTx(tx)

	row, err := q.RevokeSecret(ctx, secretsdb.RevokeSecretParams{UserID: userID, Purpose: string(purpose)})
	if errors.Is(err, pgx.ErrNoRows) {
		return Metadata{}, ErrNotFound
	}

	if err != nil {
		return Metadata{}, fmt.Errorf("revoke secret: %w", err)
	}

	if err := record(
		ctx,
		q,
		userID,
		row.ID,
		purpose,
		"revoke",
		"allowed",
		row.Version,
		row.KekID,
		uuid.Nil,
	); err != nil {
		return Metadata{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return Metadata{}, err
	}

	return metadata(row.ID, purpose, row.Version, row.RevokedAt, row.CreatedAt, row.UpdatedAt, nil), nil
}

// Delete removes the User's secret for purpose. Its audit history remains.
func (s *Service) Delete(ctx context.Context, userID uuid.UUID, purpose Purpose) error {
	if !purpose.Valid() {
		return ErrNotFound
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := s.q.WithTx(tx)

	row, err := q.DeleteSecret(ctx, secretsdb.DeleteSecretParams{UserID: userID, Purpose: string(purpose)})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}

	if err != nil {
		return fmt.Errorf("delete secret: %w", err)
	}

	if err := record(
		ctx,
		q,
		userID,
		row.ID,
		purpose,
		"delete",
		"allowed",
		row.Version,
		row.KekID,
		uuid.Nil,
	); err != nil {
		return err
	}

	return tx.Commit(ctx)
}

// Resolve returns the grant User's credential for the grant purpose, for trusted callers only.
// It requires the grant's run to be a running run of that User. The secret row is share-locked,
// so a resolution is ordered entirely before or after a revoke, replace or delete; the access is
// audited in the same transaction, and the value is released only after that commit.
func (s *Service) Resolve(ctx context.Context, grant Grant) (Value, error) {
	if grant.UserID == uuid.Nil || grant.RunID == uuid.Nil || !grant.Purpose.Valid() {
		return Value{}, ErrDenied
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Value{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := s.q.WithTx(tx)

	row, err := q.ShareSecret(ctx, secretsdb.ShareSecretParams{UserID: grant.UserID, Purpose: string(grant.Purpose)})
	if errors.Is(err, pgx.ErrNoRows) {
		return Value{}, ErrNotFound
	}

	if err != nil {
		return Value{}, fmt.Errorf("read secret: %w", err)
	}

	live, err := q.RunIsLive(ctx, secretsdb.RunIsLiveParams{ID: grant.RunID, UserID: grant.UserID})
	if err != nil {
		return Value{}, fmt.Errorf("check run: %w", err)
	}

	outcome, failure := "allowed", error(nil)

	var plaintext []byte

	switch {
	case row.RevokedAt.Valid || !live:
		outcome, failure = "denied", ErrDenied
	default:
		plaintext, err = s.ring.openValue(
			binding{grant.UserID, row.ID, grant.Purpose, row.Version},
			row.KekID,
			row.Envelope,
		)
		if err != nil {
			s.logger.ErrorContext(ctx, "secret envelope rejected", "secret_id", row.ID, "kek_id", row.KekID)

			outcome, failure = "denied", ErrIntegrity
		}
	}

	runID := grant.RunID
	if !live {
		// Only a live run is known to exist, so only it can be referenced.
		runID = uuid.Nil
	}

	err = record(ctx, q, grant.UserID, row.ID, grant.Purpose, "resolve", outcome, row.Version, row.KekID, runID)
	if err == nil {
		err = tx.Commit(ctx)
	}

	if err != nil {
		clear(plaintext)

		return Value{}, err
	}

	if failure != nil {
		return Value{}, failure
	}

	return Value{b: plaintext}, nil
}

// RotationReport summarizes one Rotate pass.
type RotationReport struct {
	// Rewrapped envelopes now use the active KEK.
	Rewrapped int
	// Skipped envelopes were replaced concurrently (already on the active KEK), or could not be
	// opened; the latter remain under their retired KEK and are counted in Remaining.
	Skipped int
	// Remaining envelopes still use a retired KEK. Remove a KEK from the ring only at zero.
	Remaining int64
}

// Rotate re-wraps every DEK held under a retired KEK with the active KEK, batch rows at a time.
// Each row is rewritten conditionally on its version and old KEK, so a concurrent replace wins
// and a concurrent resolve sees either envelope, both of which the ring opens.
func (s *Service) Rotate(ctx context.Context, batch int32) (RotationReport, error) {
	if batch <= 0 {
		batch = 100
	}

	var (
		report RotationReport
		after  uuid.UUID
	)

	for {
		rows, err := s.q.ListRetiredEnvelopes(ctx, secretsdb.ListRetiredEnvelopesParams{
			ActiveKek: s.ring.Active(), After: after, Batch: batch,
		})
		if err != nil {
			return report, fmt.Errorf("list retired envelopes: %w", err)
		}

		if len(rows) == 0 {
			break
		}

		for _, row := range rows {
			after = row.ID

			ok, err := s.rewrapOne(ctx, row)
			if err != nil {
				return report, err
			}

			if ok {
				report.Rewrapped++
			} else {
				report.Skipped++
			}
		}
	}

	remaining, err := s.q.CountRetiredEnvelopes(ctx, s.ring.Active())
	if err != nil {
		return report, fmt.Errorf("count retired envelopes: %w", err)
	}

	report.Remaining = remaining

	return report, nil
}

func (s *Service) rewrapOne(ctx context.Context, row secretsdb.ListRetiredEnvelopesRow) (bool, error) {
	purpose := Purpose(row.Purpose)

	envelope, err := s.ring.rewrap(binding{row.UserID, row.ID, purpose, row.Version}, row.KekID, row.Envelope)
	if err != nil {
		s.logger.ErrorContext(ctx, "secret envelope not rotated", "secret_id", row.ID, "kek_id", row.KekID)

		return false, nil
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := s.q.WithTx(tx)

	n, err := q.RewrapSecret(ctx, secretsdb.RewrapSecretParams{
		NewKek: s.ring.Active(), Envelope: envelope, ID: row.ID, Version: row.Version, OldKek: row.KekID,
	})
	if err != nil {
		return false, fmt.Errorf("rewrap secret: %w", err)
	}

	if n == 0 {
		return false, nil
	}

	if err := record(
		ctx,
		q,
		row.UserID,
		row.ID,
		purpose,
		"rotate",
		"allowed",
		row.Version,
		s.ring.Active(),
		uuid.Nil,
	); err != nil {
		return false, err
	}

	return true, tx.Commit(ctx)
}

func record(
	ctx context.Context,
	q *secretsdb.Queries,
	userID, secretID uuid.UUID,
	purpose Purpose,
	action, outcome string,
	version int32,
	kekID string,
	runID uuid.UUID,
) error {
	err := q.RecordAccess(ctx, secretsdb.RecordAccessParams{
		UserID: userID, SecretID: secretID, Purpose: string(purpose), Action: action, Outcome: outcome,
		Version: version, KekID: kekID, RunID: uuid.NullUUID{UUID: runID, Valid: runID != uuid.Nil},
	})
	if err != nil {
		return fmt.Errorf("record secret access: %w", err)
	}

	return nil
}

func metadata(
	id uuid.UUID,
	purpose Purpose,
	version int32,
	revokedAt pgtype.Timestamptz,
	created, updated time.Time,
	lastResolved *time.Time,
) Metadata {
	return Metadata{
		ID: id, Purpose: purpose, Version: version, Revoked: revokedAt.Valid,
		CreatedAt: created, UpdatedAt: updated, LastResolvedAt: lastResolved,
	}
}
