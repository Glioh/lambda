package project

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/project/internal/projectdb"
)

// MaxNameChars is the longest name a Project Workspace may have.
const MaxNameChars = 100

// MaxPageSize is the most Project Workspaces one List call returns.
const MaxPageSize = 100

const defaultNameWords = 10

var (
	// ErrNotFound reports a Project Workspace that does not exist or belongs to another
	// User; callers cannot tell the two apart.
	ErrNotFound = errors.New("project workspace not found")
	// ErrNameEmpty rejects a blank manual name.
	ErrNameEmpty = errors.New("name cannot be empty")
	// ErrNameInvalid rejects a manual name PostgreSQL cannot store: invalid UTF-8 or a NUL
	// character.
	ErrNameInvalid = errors.New("name must be valid UTF-8 without NUL characters")
	// ErrNameTooLong rejects a manual name over MaxNameChars.
	ErrNameTooLong = fmt.Errorf("name cannot be longer than %d characters", MaxNameChars)
)

// NameSource is where a Project Workspace's name came from (ADR 0007).
type NameSource string

const (
	// NameDefault is the name derived from the first Message; an automatic title may
	// replace it.
	NameDefault NameSource = "default"
	// NameGenerated is an automatic title.
	NameGenerated NameSource = "generated"
	// NameUser is a name the User chose. Nothing automatic replaces it.
	NameUser NameSource = "user"
)

// Workspace is a Project Workspace as its User sees it.
type Workspace struct {
	ID         uuid.UUID
	ChatID     uuid.UUID
	Name       string
	NameSource NameSource
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// Cursor is a position in the sidebar order: List returns Workspaces after it.
type Cursor struct {
	UpdatedAt time.Time
	ID        uuid.UUID
}

// Page is one page of the sidebar. Next is nil on the last page.
type Page struct {
	Workspaces []Workspace
	Next       *Cursor
}

// Service reads and changes Users' Project Workspaces. It is safe for concurrent use.
type Service struct {
	pool        *pgxpool.Pool
	attachments *attachment.Service
	queries     *projectdb.Queries
}

// NewService returns a Service that queries pool.
func NewService(pool *pgxpool.Pool, attachments ...*attachment.Service) *Service {
	s := &Service{pool: pool, queries: projectdb.New(pool)}
	if len(attachments) > 0 {
		s.attachments = attachments[0]
	}

	return s
}

// DefaultName names a new Project Workspace after the first words of its first Message,
// cut to MaxNameChars like any other name.
func DefaultName(firstMessage string) string {
	words := strings.Fields(firstMessage)
	if len(words) == 0 {
		return "New project"
	}

	return truncateName(strings.Join(words[:min(len(words), defaultNameWords)], " "))
}

func truncateName(name string) string {
	if utf8.RuneCountInString(name) <= MaxNameChars {
		return name
	}

	return strings.TrimSpace(string([]rune(name)[:MaxNameChars]))
}

// List returns up to size of the User's Project Workspaces, most recently active first,
// starting after the cursor (nil for the first page). size is clamped to 1..MaxPageSize.
func (s *Service) List(ctx context.Context, userID uuid.UUID, after *Cursor, size int) (Page, error) {
	size = min(max(size, 1), MaxPageSize)

	before := Cursor{UpdatedAt: time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC), ID: uuid.Max}
	if after != nil {
		before = *after
	}

	rows, err := s.queries.ListProjectWorkspaces(ctx, projectdb.ListProjectWorkspacesParams{
		UserID:          userID,
		BeforeUpdatedAt: before.UpdatedAt,
		BeforeID:        before.ID,
		PageSize:        int32(size + 1),
	})
	if err != nil {
		return Page{}, fmt.Errorf("list project workspaces: %w", err)
	}

	page := Page{Workspaces: make([]Workspace, 0, min(len(rows), size))}
	for _, r := range rows[:min(len(rows), size)] {
		page.Workspaces = append(page.Workspaces, Workspace{
			ID: r.ID, ChatID: r.ChatID, Name: r.Name, NameSource: NameSource(r.NameSource),
			CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		})
	}

	if len(rows) > size {
		last := page.Workspaces[size-1]
		page.Next = &Cursor{UpdatedAt: last.UpdatedAt, ID: last.ID}
	}

	return page, nil
}

// Get returns one of the User's Project Workspaces, or ErrNotFound.
func (s *Service) Get(ctx context.Context, userID, id uuid.UUID) (Workspace, error) {
	r, err := s.queries.GetProjectWorkspace(ctx, projectdb.GetProjectWorkspaceParams{ID: id, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Workspace{}, ErrNotFound
	}

	if err != nil {
		return Workspace{}, fmt.Errorf("get project workspace: %w", err)
	}

	return Workspace{
		ID: r.ID, ChatID: r.ChatID, Name: r.Name, NameSource: NameSource(r.NameSource),
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}, nil
}

// Rename gives one of the User's Project Workspaces a name of their choosing, at any time,
// and returns it trimmed. No automatic title replaces it afterwards.
func (s *Service) Rename(ctx context.Context, userID, id uuid.UUID, name string) (string, error) {
	name = strings.TrimSpace(name)

	switch {
	case name == "":
		return "", ErrNameEmpty
	case !utf8.ValidString(name) || strings.ContainsRune(name, 0):
		return "", ErrNameInvalid
	case utf8.RuneCountInString(name) > MaxNameChars:
		return "", ErrNameTooLong
	}

	n, err := s.queries.RenameProjectWorkspace(
		ctx,
		projectdb.RenameProjectWorkspaceParams{Name: name, ID: id, UserID: userID},
	)
	if err != nil {
		return "", fmt.Errorf("rename project workspace: %w", err)
	}

	if n == 0 {
		return "", ErrNotFound
	}

	return name, nil
}

// SetGeneratedName saves an automatic title, trimmed and cut to MaxNameChars, but only
// over the default name: it reports false, changing nothing, when the User has renamed the
// Workspace, a title was already generated, or the Workspace is gone. A blank title is
// ignored, so a failed attempt leaves the default name in place.
func (s *Service) SetGeneratedName(ctx context.Context, userID, id uuid.UUID, title string) (bool, error) {
	title = strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(title, "\x00", ""), "\uFFFD"))
	if title == "" {
		return false, nil
	}

	title = truncateName(title)

	n, err := s.queries.SetGeneratedProjectWorkspaceName(
		ctx,
		projectdb.SetGeneratedProjectWorkspaceNameParams{Name: title, ID: id, UserID: userID},
	)
	if err != nil {
		return false, fmt.Errorf("set generated project workspace name: %w", err)
	}

	return n > 0, nil
}

// Delete deletes one of the User's Project Workspaces with everything it owns, or returns
// ErrNotFound.
func (s *Service) Delete(ctx context.Context, userID, id uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := s.queries.WithTx(tx)
	if _, err := q.LockProjectForDeletion(
		ctx,
		projectdb.LockProjectForDeletionParams{ID: id, UserID: userID},
	); errors.Is(
		err,
		pgx.ErrNoRows,
	) {
		return ErrNotFound
	} else if err != nil {
		return err
	}

	var keys []string
	if s.attachments != nil {
		keys, err = s.attachments.ProjectKeysTx(ctx, tx, id)
		if err != nil {
			return err
		}
	}

	if _, err := q.DeleteProjectWorkspace(
		ctx,
		projectdb.DeleteProjectWorkspaceParams{ID: id, UserID: userID},
	); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return err
	}

	if s.attachments != nil {
		s.attachments.DeleteObjects(ctx, keys)
	}

	return nil
}

// CreateTx creates a Project Workspace with its default name inside the caller's
// transaction. The returned Workspace has no ChatID; the caller creates its Chat in the
// same transaction.
func (s *Service) CreateTx(ctx context.Context, tx pgx.Tx, userID uuid.UUID, name string) (Workspace, error) {
	r, err := s.queries.WithTx(tx).CreateProjectWorkspace(
		ctx,
		projectdb.CreateProjectWorkspaceParams{UserID: userID, Name: name},
	)
	if err != nil {
		return Workspace{}, fmt.Errorf("create project workspace: %w", err)
	}

	return Workspace{
		ID: r.ID, Name: r.Name, NameSource: NameSource(r.NameSource), CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}, nil
}

// HoldTx keeps a Project Workspace from being deleted until the caller's transaction ends,
// without blocking other transactions that hold or touch it. A Chat history change calls
// it before locking the Chat, the order a delete cascading to the Chat uses. It returns
// ErrNotFound when the Workspace is gone, for example deleted while the caller waited.
func (s *Service) HoldTx(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	n, err := s.queries.WithTx(tx).HoldProjectWorkspace(ctx, id)
	if err != nil {
		return fmt.Errorf("hold project workspace: %w", err)
	}

	if n == 0 {
		return ErrNotFound
	}

	return nil
}

// TouchTx records activity in a Project Workspace inside the caller's transaction. Its row
// lock makes concurrent touches of one Workspace wait for each other until commit, so the
// caller should touch last, after its other work.
func (s *Service) TouchTx(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	n, err := s.queries.WithTx(tx).TouchProjectWorkspace(ctx, id)
	if err != nil {
		return fmt.Errorf("touch project workspace: %w", err)
	}

	if n == 0 {
		return ErrNotFound
	}

	return nil
}
