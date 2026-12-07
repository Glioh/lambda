package chat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Glioh/lambda/apps/api/internal/chat/internal/chatdb"
)

const (
	requestRetentionHours = 24
	expiredBatchSize      = 100
	requestWaitTimeout    = "3s"
	lockNotAvailable      = "55P03"
	// MaxRequestKeyChars is the longest Idempotency-Key accepted.
	MaxRequestKeyChars = 255
)

var (
	// ErrRequestKeyReused reports an Idempotency-Key already used for a different request.
	ErrRequestKeyReused = errors.New("idempotency key was already used for a different request")
	// ErrRequestInProgress reports that the first request with this Idempotency-Key is still
	// running after requestWaitTimeout.
	ErrRequestInProgress = errors.New("a request with this idempotency key is still in progress")
	// ErrInvalidRequestKey rejects an Idempotency-Key that is not 1 to 255 visible ASCII
	// characters, the IETF draft's sf-string without spaces.
	ErrInvalidRequestKey = errors.New("idempotency key must be 1 to 255 visible ASCII characters")
)

type request struct {
	key         string
	fingerprint []byte
}

func newRequest(key, operation string, args ...string) request {
	h := sha256.New()
	for _, part := range append([]string{operation}, args...) {
		_ = binary.Write(h, binary.BigEndian, uint64(len(part)))
		h.Write([]byte(part))
	}

	return request{key: key, fingerprint: h.Sum(nil)}
}

func (r request) validate() error {
	if r.key == "" {
		return nil
	}

	if len(r.key) > MaxRequestKeyChars {
		return ErrInvalidRequestKey
	}

	for _, c := range []byte(r.key) {
		if c < '!' || c > '~' {
			return ErrInvalidRequestKey
		}
	}

	return nil
}

func inTx[T any](
	ctx context.Context,
	s *Service,
	userID uuid.UUID,
	r request,
	do func(pgx.Tx) (T, uuid.UUID, error),
) (T, error) {
	var result T

	if err := r.validate(); err != nil {
		return result, err
	}

	if r.key != "" {
		if err := s.queries.DeleteExpiredChatRequests(ctx, chatdb.DeleteExpiredChatRequestsParams{
			UserID: userID, IdempotencyKey: r.key, RetentionHours: requestRetentionHours, BatchSize: expiredBatchSize,
		}); err != nil {
			return result, fmt.Errorf("delete expired chat requests: %w", err)
		}
	}

	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error

		result, err = once(ctx, s.queries.WithTx(tx), userID, r, func() (T, uuid.UUID, error) { return do(tx) })

		return err
	})

	return result, err
}

func once[T any](
	ctx context.Context,
	q *chatdb.Queries,
	userID uuid.UUID,
	r request,
	do func() (T, uuid.UUID, error),
) (T, error) {
	var zero T

	if r.key == "" {
		result, _, err := do()
		return result, err
	}

	claimed, err := claim(ctx, q, userID, r)
	if err != nil {
		return zero, err
	}

	if !claimed {
		stored, err := q.GetChatRequest(ctx, chatdb.GetChatRequestParams{UserID: userID, IdempotencyKey: r.key})
		if err != nil {
			return zero, fmt.Errorf("get chat request: %w", err)
		}

		if !bytes.Equal(stored.Fingerprint, r.fingerprint) {
			return zero, ErrRequestKeyReused
		}

		var result T
		if err := json.Unmarshal(stored.Result, &result); err != nil {
			return zero, fmt.Errorf("replay chat request: %w", err)
		}

		return result, nil
	}

	result, chatID, err := do()
	if err != nil {
		return zero, err
	}

	encoded, err := json.Marshal(result)
	if err != nil {
		return zero, fmt.Errorf("record chat request: %w", err)
	}

	if err := q.SetChatRequestResult(ctx, chatdb.SetChatRequestResultParams{
		UserID: userID, IdempotencyKey: r.key, Result: encoded, ChatID: uuid.NullUUID{UUID: chatID, Valid: true},
	}); err != nil {
		return zero, fmt.Errorf("record chat request: %w", err)
	}

	return result, nil
}

func claim(ctx context.Context, q *chatdb.Queries, userID uuid.UUID, r request) (bool, error) {
	previous, err := q.GetLockTimeout(ctx)
	if err != nil {
		return false, fmt.Errorf("claim chat request: %w", err)
	}

	if err := q.SetLockTimeout(ctx, requestWaitTimeout); err != nil {
		return false, fmt.Errorf("claim chat request: %w", err)
	}

	claimed, err := q.ClaimChatRequest(ctx, chatdb.ClaimChatRequestParams{
		UserID: userID, IdempotencyKey: r.key, Fingerprint: r.fingerprint,
	})
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == lockNotAvailable {
		return false, ErrRequestInProgress
	}

	if err != nil {
		return false, fmt.Errorf("claim chat request: %w", err)
	}

	if err := q.SetLockTimeout(ctx, previous); err != nil {
		return false, fmt.Errorf("claim chat request: %w", err)
	}

	return claimed > 0, nil
}
