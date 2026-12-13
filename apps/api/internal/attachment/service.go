// Package attachment owns private image validation, association and cleanup.
package attachment

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/attachment/internal/attachmentdb"
	"github.com/Glioh/lambda/apps/api/internal/storage"
)

const (
	// MaxBytes bounds each uploaded image before decoding.
	MaxBytes = 4 * 1024 * 1024
	// MaxTotalBytes bounds the images linked to one Message.
	MaxTotalBytes = 3 * 1024 * 1024
	// MaxPerMessage is the maximum number of images in a Message or model request.
	MaxPerMessage = 4
)

var (
	// ErrNotFound hides the existence of another User's Attachment.
	ErrNotFound = errors.New("attachment not found")
	// ErrInvalid rejects invalid images or invalid Attachment associations.
	ErrInvalid = errors.New("invalid attachment")
	// ErrRateLimited bounds upload issuance and pending objects per User.
	ErrRateLimited = errors.New("attachment upload limit reached")
)

// Service owns Attachment metadata and its private object store.
type Service struct {
	pool    *pgxpool.Pool
	queries *attachmentdb.Queries
	store   storage.Store
	deleted *storage.Deletions
	logger  *slog.Logger
}

// OrphanSweepEvery is how often the orphan sweep lists the bucket. Every row deletion records its
// object in the deletion queue, so the sweep is only a backstop for objects that never had a row
// (for example a PUT through a still-valid upload URL after its Attachment was deleted).
const OrphanSweepEvery = 24 * time.Hour

// NewService connects Attachment operations to the database and object store.
func NewService(pool *pgxpool.Pool, store storage.Store, logger *slog.Logger) *Service {
	return &Service{
		pool: pool, queries: attachmentdb.New(pool), store: store, logger: logger,
		deleted: storage.NewDeletions(pool, store, storage.DeletionRetry{}, logger),
	}
}

// Metadata contains no image payload or storage key.
type Metadata struct {
	ID       uuid.UUID `json:"id"`
	MimeType string    `json:"mimeType"`
	ByteSize int32     `json:"byteSize"`
	Width    int32     `json:"width"`
	Height   int32     `json:"height"`
}

func metadata(a attachmentdb.Attachment) Metadata {
	return Metadata{ID: a.ID, MimeType: a.MimeType, ByteSize: a.ByteSize, Width: a.Width.Int32, Height: a.Height.Int32}
}

// Upload is an Attachment ID and the direct PUT capability for its pending object.
type Upload struct {
	ID uuid.UUID `json:"id"`
	storage.Upload
}

// Request reserves a pending Attachment and issues a five-minute direct PUT URL.
func (s *Service) Request(ctx context.Context, userID uuid.UUID, mime string, size int64) (Upload, error) {
	if !acceptedMIME(mime) || size <= 0 || size > MaxBytes {
		return Upload{}, ErrInvalid
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Upload{}, err
	}

	defer func() { _ = tx.Rollback(ctx) }()

	q := s.queries.WithTx(tx)

	n, err := q.IssueUpload(ctx, userID)
	if err != nil {
		return Upload{}, err
	}

	if n == 0 {
		return Upload{}, ErrRateLimited
	}

	pending, err := q.CountPending(ctx, userID)
	if err != nil {
		return Upload{}, err
	}

	if pending >= 20 {
		return Upload{}, ErrRateLimited
	}

	id := uuid.New()
	key := "u/" + userID.String() + "/" + id.String()

	_, err = q.CreatePendingAttachment(
		ctx,
		attachmentdb.CreatePendingAttachmentParams{
			ID:        id,
			UserID:    userID,
			ObjectKey: key,
			MimeType:  mime,
			ByteSize:  int32(size),
		},
	)
	if err != nil {
		return Upload{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return Upload{}, err
	}
	// Signing is local, but no external dependency is called with a transaction open.
	upload, err := s.store.UploadURL(ctx, key, mime, size)
	if err != nil {
		_ = s.discardPending(ctx, id)
		return Upload{}, err
	}

	return Upload{ID: id, Upload: upload}, nil
}

func (s *Service) owned(ctx context.Context, userID, id uuid.UUID) (attachmentdb.Attachment, error) {
	a, err := s.queries.GetOwnedAttachment(ctx, attachmentdb.GetOwnedAttachmentParams{ID: id, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}

	return a, err
}

// Complete downloads and fully validates the pending image before publishing metadata.
func (s *Service) Complete(ctx context.Context, userID, id uuid.UUID) (Metadata, error) {
	a, err := s.owned(ctx, userID, id)
	if err != nil {
		return Metadata{}, err
	}

	if a.Status == attachmentdb.AttachmentStatusReady {
		return metadata(a), nil
	}

	object, err := s.store.Head(ctx, a.ObjectKey)
	if err != nil {
		return Metadata{}, err
	}

	if object.Size != int64(a.ByteSize) {
		return Metadata{}, errors.Join(ErrInvalid, s.discardPending(ctx, id))
	}

	data, err := s.store.Get(ctx, a.ObjectKey, MaxBytes)
	if err != nil {
		return Metadata{}, err
	}

	width, height, err := validate(data, a.MimeType, int(a.ByteSize))
	if err != nil {
		return Metadata{}, errors.Join(ErrInvalid, s.discardPending(ctx, id))
	}
	// Each attempt uses a different immutable key: concurrent finalizations cannot
	// replace the winner, and the still-valid PUT capability only names the staging key.
	key := a.ObjectKey + "/ready/" + uuid.NewString()
	if err := s.store.Put(ctx, key, a.MimeType, data); err != nil {
		return Metadata{}, err
	}

	ready, err := s.queries.ReadyAttachment(
		ctx,
		attachmentdb.ReadyAttachmentParams{
			ID:        id,
			ObjectKey: key,
			Width:     pgtype.Int4{Int32: width, Valid: true},
			Height:    pgtype.Int4{Int32: height, Valid: true},
		},
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// The row was not pending, so it can never reference this attempt's key. Any other
			// error may hide a committed update; the orphan sweep re-checks references then.
			s.discardUnreferenced(ctx, key)

			current, getErr := s.owned(ctx, userID, id)
			if getErr == nil && current.Status == attachmentdb.AttachmentStatusReady {
				return metadata(current), nil
			}

			return Metadata{}, ErrNotFound
		}

		return Metadata{}, err
	}

	// The trigger recorded the replaced staging key in the update's transaction.
	s.deleted.Delete(ctx, a.ObjectKey)

	return metadata(ready), nil
}

func (s *Service) discardPending(ctx context.Context, id uuid.UUID) error {
	key, err := s.queries.DeletePending(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}

	if err != nil {
		return err
	}

	s.deleted.Delete(ctx, key)

	return nil
}

func (s *Service) discardUnreferenced(ctx context.Context, key string) {
	if err := s.deleted.Enqueue(ctx, key); err != nil {
		s.logger.WarnContext(ctx, "Attachment object deletion deferred to orphan sweep", "error", err)

		return
	}

	s.deleted.Delete(ctx, key)
}

// Read returns an owner-only, hourly stable read capability for a ready image.
func (s *Service) Read(ctx context.Context, userID, id uuid.UUID) (string, error) {
	a, err := s.owned(ctx, userID, id)
	if err != nil {
		return "", err
	}

	if a.Status != attachmentdb.AttachmentStatusReady {
		return "", ErrNotFound
	}

	return s.store.ReadURL(ctx, a.ObjectKey, time.Now())
}

// Delete removes an unused Attachment's row, which records its object in the deletion queue,
// then attempts the object deletion.
// Linked Attachments are removed only with their Message or Project Workspace.
func (s *Service) Delete(ctx context.Context, userID, id uuid.UUID) error {
	key, err := s.queries.DeleteUnattached(ctx, attachmentdb.DeleteUnattachedParams{ID: id, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}

	if err != nil {
		return err
	}

	s.deleted.Delete(ctx, key)

	return nil
}

// LinkTx links ready, owned and unused Attachments atomically with the Message.
// Sorting locks prevents two Chats linking overlapping sets in opposite orders.
func (s *Service) LinkTx(
	ctx context.Context,
	tx pgx.Tx,
	userID, messageID uuid.UUID,
	ids []uuid.UUID,
) ([]Metadata, error) {
	if len(ids) > MaxPerMessage {
		return nil, ErrInvalid
	}

	q := s.queries.WithTx(tx)

	return link(ctx, q, userID, messageID, ids)
}

// Sweep removes unattached rows older than 24 hours; their objects are recorded in the deletion
// queue by the same statement and attempted at once.
func (s *Service) Sweep(ctx context.Context) error {
	keys, err := s.queries.DeleteExpiredAttachments(ctx)
	if err != nil {
		return err
	}

	s.deleted.Delete(ctx, keys...)

	return nil
}

// SweepOrphans is the backstop for objects that never got a deletion record: it deletes
// Lambda-shaped objects older than 24 hours that no row references. Recent objects get the
// grace period so in-flight finalizations and upload URLs are untouched.
func (s *Service) SweepOrphans(ctx context.Context) error {
	cutoff := time.Now().Add(-24 * time.Hour)

	return s.store.List(ctx, func(object storage.Object) error {
		if !ownedObjectKey(object.Key) || !object.Modified.Before(cutoff) {
			return nil
		}

		referenced, err := s.queries.ObjectReferenced(ctx, object.Key)
		if err != nil {
			return err
		}

		if !referenced {
			return s.store.Delete(ctx, object.Key)
		}

		return nil
	})
}

// RunSweep runs Sweep hourly and SweepOrphans every OrphanSweepEvery until ctx is cancelled. It is
// the in-process scheduler used only when Temporal is not configured.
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
			s.logger.ErrorContext(ctx, "Attachment sweep failed", "error", err)
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func invalid(reason string) error { return fmt.Errorf("%w: %s", ErrInvalid, reason) }

// File is a ready Attachment's validated bytes, for a consumer that was authorized by the
// caller (for example a run copying a Chat's image into its sandbox).
type File struct {
	ID       uuid.UUID
	MimeType string
	Data     []byte
}

// ChatFile returns the bytes of a ready Attachment that belongs to userID and is linked to a
// Message of chatID. Anything else, including another User's Attachment or one that is pending
// or unlinked, is ErrNotFound. The caller derives userID and chatID from persisted state.
func (s *Service) ChatFile(ctx context.Context, userID, chatID, id uuid.UUID) (File, error) {
	a, err := s.queries.GetChatAttachment(
		ctx,
		attachmentdb.GetChatAttachmentParams{ID: id, UserID: userID, ChatID: chatID},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return File{}, ErrNotFound
	}

	if err != nil {
		return File{}, err
	}

	data, err := s.store.Get(ctx, a.ObjectKey, MaxBytes)
	if err != nil {
		return File{}, err
	}

	if int64(len(data)) != int64(a.ByteSize) {
		return File{}, ErrInvalid
	}

	if _, _, err := validate(data, a.MimeType, int(a.ByteSize)); err != nil {
		return File{}, ErrInvalid
	}

	return File{ID: a.ID, MimeType: a.MimeType, Data: data}, nil
}
