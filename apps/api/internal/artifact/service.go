// Package artifact owns files a run copies into or publishes out of its disposable sandbox:
// the authorization of what may enter, the validation of what may leave, and the durable
// artifact record that makes an output real. A sandbox file or an uploaded object alone is
// never a published artifact; only a committed row is.
package artifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/artifact/internal/artifactdb"
	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/storage"
)

// Default limits. They are deliberately small: the sandbox is disposable and an Artifact is
// read back whole into memory by the host.
const (
	DefaultMaxFileBytes = 25 << 20
	DefaultMaxFiles     = 10
	DefaultMaxRunBytes  = 50 << 20

	keyPrefix   = "u/"
	staleAfter  = time.Hour
	objectGrace = 24 * time.Hour
	opTimeout   = 30 * time.Second
)

// OrphanSweepEvery is how often the orphan sweep lists the bucket. Every row that releases or
// deletes its object records the key in the deletion queue (including cascades from Chat
// deletion), so the sweep is only a backstop for objects that never had a recorded key.
const OrphanSweepEvery = 24 * time.Hour

var (
	// ErrNotFound hides the existence of another User's Artifact and of one that is not committed.
	ErrNotFound = errors.New("artifact not found")
	// ErrInvalid rejects a malformed request.
	ErrInvalid = errors.New("invalid artifact request")
	// ErrRunNotActive means the persisted run is missing or no longer running.
	ErrRunNotActive = errors.New("artifact run is not active")
)

// Limits bound what one run may publish. Zero fields use the defaults.
type Limits struct {
	MaxFileBytes int64
	MaxFiles     int
	MaxRunBytes  int64
}

func (l Limits) withDefaults() (Limits, error) {
	if l.MaxFileBytes == 0 {
		l.MaxFileBytes = DefaultMaxFileBytes
	}

	if l.MaxFiles == 0 {
		l.MaxFiles = DefaultMaxFiles
	}

	if l.MaxRunBytes == 0 {
		l.MaxRunBytes = DefaultMaxRunBytes
	}

	if l.MaxFileBytes < 1 || l.MaxFiles < 1 || l.MaxRunBytes < l.MaxFileBytes {
		return l, errors.New("artifact limits are out of range")
	}

	return l, nil
}

// Service coordinates the sandbox, object storage and the Artifact table.
type Service struct {
	pool        *pgxpool.Pool
	q           *artifactdb.Queries
	sandbox     *sandbox.Service
	attachments *attachment.Service
	store       storage.Store
	deleted     *storage.Deletions
	limits      Limits
	logger      *slog.Logger
}

// NewService builds the artifact owner.
func NewService(
	pool *pgxpool.Pool,
	sandboxes *sandbox.Service,
	attachments *attachment.Service,
	store storage.Store,
	limits Limits,
	logger *slog.Logger,
) (*Service, error) {
	limits, err := limits.withDefaults()
	if err != nil {
		return nil, err
	}

	if pool == nil || sandboxes == nil || attachments == nil || store == nil || logger == nil {
		return nil, errors.New("artifact service requires a pool, sandbox, attachments, store and logger")
	}

	return &Service{
		pool: pool, q: artifactdb.New(pool), sandbox: sandboxes, attachments: attachments, store: store,
		deleted: storage.NewDeletions(pool, store, storage.DeletionRetry{}, logger), limits: limits, logger: logger,
	}, nil
}

// Limits returns the effective limits.
func (s *Service) Limits() Limits { return s.limits }

// PublishJSON stores host-validated tool data without creating a sandbox. Authorization,
// caps, verified upload and run-fenced commit use the same Artifact lifecycle as files.
func (s *Service) PublishJSON(
	ctx context.Context,
	userID, runID uuid.UUID,
	name string,
	value json.RawMessage,
) (Metadata, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()

	if userID == uuid.Nil || runID == uuid.Nil || len(value) == 0 || int64(len(value)) > s.limits.MaxFileBytes ||
		!contentMatches("application/json", value) {
		return Metadata{}, ErrInvalid
	}

	if _, err := sandbox.ConfinePath(
		sandbox.OutputRoot,
		name,
	); err != nil || strings.Contains(name, "/") ||
		!strings.HasSuffix(name, ".json") {
		return Metadata{}, ErrInvalid
	}

	scope, err := s.q.GetArtifactRunScope(ctx, runID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && scope.UserID != userID {
		return Metadata{}, ErrNotFound
	}

	if err != nil {
		return Metadata{}, err
	}

	if scope.Status != "running" {
		return Metadata{}, ErrRunNotActive
	}

	sum := sha256.Sum256(value)

	result := s.persist(
		ctx,
		scope,
		name,
		value,
		sum[:],
		Result{Path: name, ContentType: "application/json", ByteSize: int64(len(value)), SHA256: sum[:]},
	)
	if !result.Committed {
		return Metadata{}, ErrInvalid
	}

	return s.Get(ctx, userID, result.ArtifactID)
}

// CopyInput copies one ready Attachment into the run's sandbox input root and returns its
// sandbox path. userID is the authenticated owner explicitly selecting this Attachment; never
// call this from a model-selected ID or automatically enumerate Chat history. The Attachment must
// belong to that User and be linked to a Message of that Chat; the destination name is derived
// from the Attachment ID and type, never supplied. The bytes are read host-side from object
// storage and written through the sandbox provider; no URL or credential enters the sandbox.
func (s *Service) CopyInput(ctx context.Context, userID, runID, attachmentID uuid.UUID) (string, error) {
	if userID == uuid.Nil || runID == uuid.Nil || attachmentID == uuid.Nil {
		return "", ErrInvalid
	}

	scope, err := s.q.GetArtifactRunScope(ctx, runID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && scope.Status != "running" {
		return "", ErrRunNotActive
	}

	if err != nil {
		return "", err
	}

	if scope.UserID != userID {
		return "", ErrNotFound
	}

	file, err := s.attachments.ChatFile(ctx, scope.UserID, scope.ChatID, attachmentID)
	if errors.Is(err, attachment.ErrNotFound) {
		return "", ErrNotFound
	}

	if err != nil {
		return "", err
	}

	ext := map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp"}[file.MimeType]
	if ext == "" {
		return "", ErrInvalid
	}

	if err := s.admitInput(ctx, scope, file); err != nil {
		return "", err
	}

	return s.sandbox.WriteInput(ctx, runID, file.ID.String()+ext, file.Data)
}

func (s *Service) admitInput(ctx context.Context, scope artifactdb.GetArtifactRunScopeRow, file attachment.File) error {
	if int64(len(file.Data)) > s.limits.MaxFileBytes {
		return ErrInvalid
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}

	defer func() { _ = tx.Rollback(ctx) }()

	q := s.q.WithTx(tx)
	if _, err := q.LockRunningRun(ctx, scope.RunID); err != nil {
		return ErrRunNotActive
	}

	sum := sha256.Sum256(file.Data)

	existing, err := q.GetRunInput(ctx, artifactdb.GetRunInputParams{RunID: scope.RunID, AttachmentID: file.ID})
	if err == nil {
		if existing.ByteSize != int64(len(file.Data)) || subtle.ConstantTimeCompare(existing.Sha256, sum[:]) != 1 {
			return ErrInvalid
		}

		return nil
	}

	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}

	totals, err := q.RunInputTotals(ctx, scope.RunID)
	if err != nil {
		return err
	}

	if totals.Files >= int64(s.limits.MaxFiles) || totals.Bytes+int64(len(file.Data)) > s.limits.MaxRunBytes {
		return ErrInvalid
	}

	if err := q.RecordRunInput(ctx, artifactdb.RecordRunInputParams{
		RunID:        scope.RunID,
		UserID:       scope.UserID,
		AttachmentID: file.ID,
		ByteSize:     int64(len(file.Data)),
		Sha256:       sum[:],
	}); err != nil {
		return err
	}

	return tx.Commit(ctx)
}

// Output declares one file to collect, relative to the sandbox output root.
type Output struct {
	Path string
	// SHA256, when set, is the digest the caller expects; a different digest is rejected.
	SHA256 []byte
	// ContentType, when set, must equal the type found by content sniffing.
	ContentType string
}

// Result is the outcome for one declared output. Only Committed is success: every other
// status leaves no readable object and no committed row.
type Result struct {
	Path        string
	Committed   bool
	Reason      string
	ArtifactID  uuid.UUID
	ContentType string
	ByteSize    int64
	SHA256      []byte
}

// Publish collects the declared outputs from the run's sandbox and commits each valid one. The
// run and User come from persisted state. Results are in request order; a rejected file does
// not stop the others. The returned error is for failures that prevent any decision (invalid
// request, inactive run); per-file failures are in Result.Reason.
func (s *Service) Publish(ctx context.Context, runID uuid.UUID, outputs []Output) ([]Result, error) {
	if runID == uuid.Nil || len(outputs) == 0 || len(outputs) > s.limits.MaxFiles {
		return nil, ErrInvalid
	}

	scope, err := s.q.GetArtifactRunScope(ctx, runID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && scope.Status != "running" {
		return nil, ErrRunNotActive
	}

	if err != nil {
		return nil, err
	}

	results := make([]Result, 0, len(outputs))
	for _, out := range outputs {
		results = append(results, s.publishOne(ctx, scope, out))
	}

	return results, nil
}

func (s *Service) publishOne(ctx context.Context, scope artifactdb.GetArtifactRunScopeRow, out Output) Result {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()

	res := Result{Path: out.Path}

	reject := func(reason string) Result {
		res.Reason = reason

		return res
	}

	if out.SHA256 != nil && len(out.SHA256) != sha256.Size {
		return reject(ReasonInvalidPath)
	}

	file, err := s.sandbox.OpenOutput(ctx, scope.RunID, out.Path)

	switch {
	case errors.Is(err, sandbox.ErrInvalidPath):
		return reject(ReasonInvalidPath)
	case errors.Is(err, sandbox.ErrNotRegularFile):
		return reject(ReasonNotRegular)
	case err != nil:
		return reject(ReasonReadFailed)
	}

	data, reason := s.readBounded(ctx, scope, file)
	if reason != "" {
		return reject(reason)
	}

	sum := sha256.Sum256(data)
	res.SHA256, res.ByteSize = sum[:], int64(len(data))

	if out.SHA256 != nil && subtle.ConstantTimeCompare(out.SHA256, sum[:]) != 1 {
		return reject(ReasonChecksumMismatch)
	}

	mime, reason := classify(out.Path, data)
	if reason != "" {
		return reject(reason)
	}

	if out.ContentType != "" && out.ContentType != mime {
		return reject(ReasonTypeMismatch)
	}

	res.ContentType = mime

	return s.persist(ctx, scope, out.Path, data, sum[:], res)
}

// readBounded streams the file with the per-file and remaining per-run caps. Exceeding either
// stops the read and reports too_large; the bytes are never truncated into a result.
func (s *Service) readBounded(
	ctx context.Context,
	scope artifactdb.GetArtifactRunScopeRow,
	file sandbox.OutputFile,
) (data []byte, reason string) {
	defer func() {
		if err := file.Body.Close(); err != nil {
			data, reason = nil, ReasonReadFailed
		}
	}()

	limit := s.limits.MaxFileBytes
	if file.Size > limit {
		return nil, ReasonTooLarge
	}

	totals, err := s.q.RunArtifactTotals(ctx, scope.RunID)
	if err != nil {
		return nil, ReasonReadFailed
	}

	if remaining := s.limits.MaxRunBytes - totals.Bytes; remaining < limit {
		limit = max(remaining, 0)
	}

	var buf bytes.Buffer

	// One byte past the limit proves the stream is larger than allowed, whatever stat said.
	n, err := io.Copy(&buf, io.LimitReader(file.Body, limit+1))
	if err != nil {
		return nil, ReasonReadFailed
	}

	if n > limit {
		if limit < s.limits.MaxFileBytes {
			return nil, ReasonRunTooLarge
		}

		return nil, ReasonTooLarge
	}

	return buf.Bytes(), ""
}

// persist reserves the row, uploads, verifies and commits. Every failure after the reservation
// ends in an incomplete row and, when the failure is certain, a deleted object.
func (s *Service) persist(
	ctx context.Context,
	scope artifactdb.GetArtifactRunScopeRow,
	name string,
	data, sum []byte,
	res Result,
) Result {
	return s.persistAs(ctx, scope, uuid.New(), name, data, sum, res)
}

// persistAs is persist under a caller-chosen Artifact identity.
func (s *Service) persistAs(
	ctx context.Context,
	scope artifactdb.GetArtifactRunScopeRow,
	id uuid.UUID,
	name string,
	data, sum []byte,
	res Result,
) Result {
	key := keyPrefix + scope.UserID.String() + "/artifacts/" + scope.RunID.String() + "/" + id.String()

	reason, err := s.reserve(ctx, scope, id, name, key, res)
	if err != nil {
		s.logger.ErrorContext(
			ctx,
			"artifact reservation failed",
			"run_id",
			scope.RunID,
			"error_class",
			sandbox.ErrorClass(err),
		)

		res.Reason = ReasonCommitFailed

		return res
	}

	if reason != "" {
		res.Reason = reason

		return res
	}

	// Network I/O happens outside any transaction.
	if err := s.upload(ctx, key, res.ContentType, data, sum); err != nil {
		s.logger.ErrorContext(ctx, "artifact upload failed", "run_id", scope.RunID, "artifact_id", id)

		res.Reason = s.abandon(ctx, id, key, ReasonUploadFailed)

		return res
	}

	committed, err := s.commit(ctx, scope.RunID, id)
	if err != nil {
		return s.commitFailed(ctx, scope, id, key, res, err)
	}

	res.Committed, res.ArtifactID = true, committed.ID

	return res
}

// Serialize the final status check with run finalization; an EXISTS snapshot alone can race cancellation.
func (s *Service) commit(ctx context.Context, runID, id uuid.UUID) (artifactdb.Artifact, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return artifactdb.Artifact{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := s.q.WithTx(tx)
	if _, err := q.LockRunningRun(ctx, runID); err != nil {
		return artifactdb.Artifact{}, err
	}

	row, err := q.CommitArtifact(ctx, id)
	if err != nil {
		return row, err
	}

	return row, tx.Commit(ctx)
}

func (s *Service) commitFailed(
	ctx context.Context,
	scope artifactdb.GetArtifactRunScopeRow,
	id uuid.UUID,
	key string,
	res Result,
	err error,
) Result {
	reason := ReasonCommitFailed
	if errors.Is(err, pgx.ErrNoRows) {
		reason = ReasonRunEnded
	}

	s.logger.ErrorContext(ctx, "artifact commit failed", "run_id", scope.RunID, "artifact_id", id)

	res.Reason = s.abandon(ctx, id, key, reason)

	// An uncertain commit (lost connection) may have succeeded: only the database can say.
	if res.Reason == ReasonCommitFailed {
		if row, getErr := s.q.GetOwnedCommittedArtifact(ctx, artifactdb.GetOwnedCommittedArtifactParams{
			ID: id, UserID: scope.UserID,
		}); getErr == nil {
			res.Committed, res.ArtifactID, res.Reason = true, row.ID, ""
		}
	}

	return res
}

func (s *Service) reserve(
	ctx context.Context,
	scope artifactdb.GetArtifactRunScopeRow,
	id uuid.UUID,
	name, key string,
	res Result,
) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}

	defer func() { _ = tx.Rollback(ctx) }()

	q := s.q.WithTx(tx)

	// The run row lock serializes this run's reservations so the count and total caps hold
	// under concurrent publications, and proves the run is still running.
	if _, err := q.LockRunningRun(ctx, scope.RunID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ReasonRunEnded, nil
		}

		return "", err
	}

	totals, err := q.RunArtifactTotals(ctx, scope.RunID)
	if err != nil {
		return "", err
	}

	switch {
	case totals.Files >= int64(s.limits.MaxFiles):
		return ReasonTooManyFiles, nil
	case totals.Bytes+res.ByteSize > s.limits.MaxRunBytes:
		return ReasonRunTooLarge, nil
	}

	_, err = q.CreatePendingArtifact(ctx, artifactdb.CreatePendingArtifactParams{
		ID:        id,
		UserID:    scope.UserID,
		RunID:     scope.RunID,
		ChatID:    scope.ChatID,
		Name:      name,
		ObjectKey: pgtype.Text{String: key, Valid: true},
		MimeType:  res.ContentType,
		ByteSize:  res.ByteSize,
		Sha256:    res.SHA256,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ReasonDuplicate, nil
	}

	if err != nil {
		return "", err
	}

	return "", tx.Commit(ctx)
}

// upload stores the bytes under the opaque key and proves the stored object is the bytes that
// were hashed.
func (s *Service) upload(ctx context.Context, key, mime string, data, sum []byte) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()

	if err := s.store.Put(ctx, key, mime, data); err != nil {
		return err
	}

	stored, err := s.store.Get(ctx, key, int64(len(data)))
	if err != nil {
		return err
	}

	got := sha256.Sum256(stored)
	if subtle.ConstantTimeCompare(got[:], sum) != 1 {
		return errors.New("stored object does not match its checksum")
	}

	return nil
}

// abandon records the failure and removes the object. Recording the row incomplete releases its
// key into the deletion queue in the same statement, so a crash before the delete leaves a queued
// key, and a row that stays pending (database unreachable) is expired by Sweep, which queues it
// the same way. It returns the reason to report.
func (s *Service) abandon(ctx context.Context, id uuid.UUID, key, reason string) string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), opTimeout)
	defer cancel()

	if _, err := s.q.FailArtifact(
		ctx,
		artifactdb.FailArtifactParams{ID: id, ErrorClass: pgtype.Text{String: reason, Valid: true}},
	); err != nil {
		// Either the row is already committed (a commit that succeeded unnoticed) or the
		// database is unreachable. Deleting the object here could destroy a committed Artifact.
		return reason
	}

	s.deleted.Delete(ctx, key)

	return reason
}

// Metadata describes a committed Artifact. It contains no storage key.
type Metadata struct {
	ID          uuid.UUID `json:"id"`
	RunID       uuid.UUID `json:"runId"`
	Name        string    `json:"name"`
	ContentType string    `json:"contentType"`
	ByteSize    int64     `json:"byteSize"`
	SHA256      []byte    `json:"sha256"`
	CreatedAt   time.Time `json:"createdAt"`
}

func metadata(a artifactdb.Artifact) Metadata {
	return Metadata{
		ID: a.ID, RunID: a.RunID, Name: a.Name, ContentType: a.MimeType, ByteSize: a.ByteSize, SHA256: a.Sha256,
		CreatedAt: a.CreatedAt,
	}
}

// Get returns the metadata of a committed Artifact owned by userID. Another User's Artifact,
// and one that is pending or incomplete, is ErrNotFound.
func (s *Service) Get(ctx context.Context, userID, id uuid.UUID) (Metadata, error) {
	a, err := s.owned(ctx, userID, id)
	if err != nil {
		return Metadata{}, err
	}

	return metadata(a), nil
}

func (s *Service) owned(ctx context.Context, userID, id uuid.UUID) (artifactdb.Artifact, error) {
	a, err := s.q.GetOwnedCommittedArtifact(ctx, artifactdb.GetOwnedCommittedArtifactParams{ID: id, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}

	return a, err
}

// List returns the committed Artifacts of a run owned by userID.
func (s *Service) List(ctx context.Context, userID, runID uuid.UUID) ([]Metadata, error) {
	rows, err := s.q.ListRunArtifacts(ctx, artifactdb.ListRunArtifactsParams{RunID: runID, UserID: userID})
	if err != nil {
		return nil, err
	}

	out := make([]Metadata, 0, len(rows))
	for _, r := range rows {
		out = append(out, metadata(r))
	}

	return out, nil
}

// Content is a committed Artifact and its verified bytes.
type Content struct {
	Metadata
	Data []byte
}

// Read returns the bytes of a committed Artifact owned by userID, re-verified against the
// committed checksum. The object key never leaves this package.
func (s *Service) Read(ctx context.Context, userID, id uuid.UUID) (Content, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()

	a, err := s.owned(ctx, userID, id)
	if err != nil {
		return Content{}, err
	}

	data, err := s.store.Get(ctx, a.ObjectKey.String, a.ByteSize)
	if err != nil {
		return Content{}, fmt.Errorf("artifact object unavailable: %w", err)
	}

	sum := sha256.Sum256(data)
	if int64(len(data)) != a.ByteSize || subtle.ConstantTimeCompare(sum[:], a.Sha256) != 1 {
		return Content{}, errors.New("artifact object failed verification")
	}

	return Content{Metadata: metadata(a), Data: data}, nil
}

// Sweep turns abandoned pending rows into incomplete; each one releases its key into the deletion
// queue in the same statement.
func (s *Service) Sweep(ctx context.Context) error {
	_, err := s.q.ExpireStalePendingArtifacts(ctx, pgtype.Interval{
		Microseconds: staleAfter.Microseconds(), Valid: true,
	})

	return err
}

// SweepOrphans is the backstop for objects that never got a deletion record (for example an
// upload that finished after its row was expired): it deletes objects under the artifact prefix
// older than the grace period that no row references. Recent objects are untouched so an
// in-flight publication is safe.
func (s *Service) SweepOrphans(ctx context.Context) error {
	cutoff := time.Now().Add(-objectGrace)

	return s.store.List(ctx, func(o storage.Object) error {
		if !artifactObjectKey(o.Key) || !o.Modified.Before(cutoff) {
			return nil
		}

		referenced, err := s.q.ArtifactObjectReferenced(ctx, pgtype.Text{String: o.Key, Valid: true})
		if err != nil {
			return err
		}

		if !referenced {
			return s.store.Delete(ctx, o.Key)
		}

		return nil
	})
}

func artifactObjectKey(key string) bool {
	parts := strings.Split(key, "/")
	if len(parts) != 5 || parts[0] != "u" || parts[2] != "artifacts" {
		return false
	}

	for _, part := range []string{parts[1], parts[3], parts[4]} {
		if id, err := uuid.Parse(part); err != nil || id.String() != part {
			return false
		}
	}

	return true
}

// RunSweep runs Sweep hourly and SweepOrphans every OrphanSweepEvery until cancellation. It is the
// in-process scheduler used only when Temporal is not configured.
func (s *Service) RunSweep(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()

	var orphansSwept time.Time

	for {
		sweepCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		err := s.Sweep(sweepCtx)

		if time.Since(orphansSwept) >= OrphanSweepEvery {
			orphansSwept = time.Now()
			err = errors.Join(err, s.SweepOrphans(sweepCtx))
		}

		cancel()

		if err != nil && ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "artifact sweep failed")
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
