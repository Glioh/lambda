package artifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Glioh/lambda/apps/api/internal/artifact/internal/artifactdb"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
)

// ErrPublicationIncomplete reports an identity whose earlier publication was recorded
// incomplete. The identity is spent: it is never published again.
var ErrPublicationIncomplete = errors.New("artifact publication is incomplete")

// PublishJSONOnce is PublishJSON under a caller-derived, stable Artifact identity, for retried
// durable activities (ADR 0017). Repeating it with the same identity and bytes returns the one
// committed Artifact without another upload; different bytes are rejected. A pending row left by
// an interrupted attempt is completed: the object key derives from the identity, so the retry
// writes the same bytes to the same key and the conditional commit admits exactly one row. No
// identity is ever published twice, and a spent (incomplete) identity is never reused.
func (s *Service) PublishJSONOnce(
	ctx context.Context,
	userID, runID, id uuid.UUID,
	name string,
	value []byte,
) (Metadata, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()

	if id == uuid.Nil || userID == uuid.Nil || runID == uuid.Nil || len(value) == 0 ||
		int64(len(value)) > s.limits.MaxFileBytes || !contentMatches("application/json", value) {
		return Metadata{}, ErrInvalid
	}

	if _, err := sandbox.ConfinePath(sandbox.OutputRoot, name); err != nil || strings.Contains(name, "/") ||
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

	sum := sha256.Sum256(value)
	res := Result{Path: name, ContentType: "application/json", ByteSize: int64(len(value)), SHA256: sum[:]}

	// At most two passes: a concurrent attempt can insert the identity between our lookup and
	// our reservation; the second pass then sees its row.
	for range 2 {
		row, err := s.q.GetRunArtifact(ctx, artifactdb.GetRunArtifactParams{ID: id, RunID: runID, UserID: userID})

		switch {
		case errors.Is(err, pgx.ErrNoRows):
			if scope.Status != "running" {
				return Metadata{}, ErrRunNotActive
			}

			result := s.persistAs(ctx, scope, id, name, value, sum[:], res)
			if result.Committed {
				return s.Get(ctx, userID, id)
			}

			if result.Reason != ReasonDuplicate {
				return Metadata{}, ErrInvalid
			}
		case err != nil:
			return Metadata{}, err
		default:
			return s.resumePublication(ctx, row, name, value, sum[:])
		}
	}

	return Metadata{}, ErrInvalid
}

func (s *Service) resumePublication(
	ctx context.Context,
	row artifactdb.Artifact,
	name string,
	value, sum []byte,
) (Metadata, error) {
	if row.Name != name || row.MimeType != "application/json" || row.ByteSize != int64(len(value)) ||
		!bytes.Equal(row.Sha256, sum) {
		return Metadata{}, ErrInvalid
	}

	switch row.Status {
	case "committed":
		return metadata(row), nil
	case "incomplete":
		return Metadata{}, ErrPublicationIncomplete
	}

	// Pending: an earlier attempt reserved the row and may or may not have uploaded. Upload the
	// identical bytes to the identity's key and commit conditionally.
	if err := s.upload(ctx, row.ObjectKey.String, row.MimeType, value, sum); err != nil {
		return Metadata{}, err
	}

	committed, err := s.commit(ctx, row.RunID, row.ID)
	if err == nil {
		return metadata(committed), nil
	}

	// Another attempt may have committed it first; only the database can say.
	again, getErr := s.q.GetRunArtifact(ctx, artifactdb.GetRunArtifactParams{
		ID: row.ID, RunID: row.RunID, UserID: row.UserID,
	})
	if getErr == nil && again.Status == "committed" {
		return metadata(again), nil
	}

	if errors.Is(err, pgx.ErrNoRows) {
		return Metadata{}, ErrRunNotActive
	}

	return Metadata{}, err
}
