package attachment

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/Glioh/lambda/apps/api/internal/attachment/internal/attachmentdb"
)

func link(
	ctx context.Context,
	q *attachmentdb.Queries,
	userID, messageID uuid.UUID,
	ids []uuid.UUID,
) ([]Metadata, error) {
	ordered := slices.Clone(ids)
	slices.SortFunc(ordered, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })

	total := int32(0)
	result := make([]Metadata, 0, len(ids))

	for i, id := range ordered {
		if i > 0 && id == ordered[i-1] {
			return nil, ErrInvalid
		}

		a, err := q.LockLinkableAttachment(ctx, attachmentdb.LockLinkableAttachmentParams{ID: id, UserID: userID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrInvalid
		}

		if err != nil {
			return nil, err
		}

		total += a.ByteSize
		if total > MaxTotalBytes {
			return nil, ErrInvalid
		}

		n, err := q.LinkAttachmentToMessage(
			ctx,
			attachmentdb.LinkAttachmentToMessageParams{
				ID:        id,
				UserID:    userID,
				MessageID: uuid.NullUUID{UUID: messageID, Valid: true},
			},
		)
		if err != nil {
			return nil, err
		}

		if n != 1 {
			return nil, ErrInvalid
		}

		result = append(result, metadata(a))
	}

	return result, nil
}

// Image is ready metadata and its model-only inline image payload.
type Image struct {
	Metadata
	DataURL string
}

// Images loads at most four newest images from authorized Messages, concurrently.
func (s *Service) Images(ctx context.Context, userID uuid.UUID, messageIDs []uuid.UUID) (map[uuid.UUID][]Image, error) {
	rows, err := s.queries.ContextAttachments(
		ctx,
		attachmentdb.ContextAttachmentsParams{UserID: userID, MessageIds: messageIDs},
	)
	if err != nil {
		return nil, err
	}

	images := make([]Image, len(rows))
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(MaxPerMessage)

	for i, a := range rows {
		group.Go(func() error {
			data, err := s.store.Get(groupCtx, a.ObjectKey, MaxBytes)
			if err != nil {
				return err
			}

			if len(data) != int(a.ByteSize) {
				return ErrInvalid
			}

			images[i] = Image{
				Metadata: metadata(a),
				DataURL:  "data:" + a.MimeType + ";base64," + base64.StdEncoding.EncodeToString(data),
			}

			return nil
		})
	}

	if err := group.Wait(); err != nil {
		return nil, err
	}

	result := make(map[uuid.UUID][]Image)
	for i, a := range rows {
		result[a.MessageID.UUID] = append(result[a.MessageID.UUID], images[i])
	}

	return result, nil
}

// KeysAfterTx snapshots objects before a locked Chat's history is truncated.
func (s *Service) KeysAfterTx(ctx context.Context, tx pgx.Tx, chatID uuid.UUID, position int32) ([]string, error) {
	return s.queries.WithTx(tx).
		ChatAttachmentKeysAfter(ctx, attachmentdb.ChatAttachmentKeysAfterParams{ChatID: chatID, AfterPosition: position})
}

// ProjectKeysTx snapshots objects before a locked Project Workspace is deleted.
func (s *Service) ProjectKeysTx(ctx context.Context, tx pgx.Tx, id uuid.UUID) ([]string, error) {
	return s.queries.WithTx(tx).ProjectAttachmentKeys(ctx, id)
}

// DeleteObjects attempts object deletion after the metadata transaction has committed. That
// transaction's cascade already recorded each key in the deletion queue, which retries failures.
func (s *Service) DeleteObjects(ctx context.Context, keys []string) {
	s.deleted.Delete(ctx, keys...)
}
