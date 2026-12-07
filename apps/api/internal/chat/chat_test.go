package chat_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

type linkedDirectory struct{}

func (linkedDirectory) LinkExternalID(context.Context, string, uuid.UUID) error { return nil }

type fixture struct {
	pool     *pgxpool.Pool
	users    *user.Service
	credits  *usage.Service
	projects *project.Service
	chats    *chat.Service
}

func newFixture(t *testing.T) fixture {
	t.Helper()

	pool := databasetest.New(t)
	f := fixture{
		pool:     pool,
		users:    user.NewService(pool, linkedDirectory{}, slog.New(slog.DiscardHandler)),
		credits:  usage.NewService(pool),
		projects: project.NewService(pool),
	}
	f.chats = chat.NewService(pool, f.projects, f.credits)

	return f
}

func (f fixture) user(t *testing.T) user.User {
	t.Helper()

	u, err := f.users.Provision(t.Context(), "user_"+uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}

	return u
}

func (f fixture) start(t *testing.T, u user.User, content string) project.Workspace {
	t.Helper()

	w, err := f.chats.Start(t.Context(), u, content, "")
	if err != nil {
		t.Fatal(err)
	}

	return w
}

func (f fixture) answer(t *testing.T, chatID uuid.UUID, typ chat.Type, content string) uuid.UUID {
	t.Helper()

	var id uuid.UUID
	if err := f.pool.QueryRow(t.Context(), `INSERT INTO messages (chat_id, position, role, type, content)
		SELECT $1, coalesce(max(position), 0) + 1, 'assistant', $2, $3 FROM messages WHERE chat_id = $1
		RETURNING id`, chatID, typ, content).Scan(&id); err != nil {
		t.Fatal(err)
	}

	return id
}

func (f fixture) remaining(t *testing.T, u user.User) int {
	t.Helper()

	s, err := f.credits.Status(t.Context(), u)
	if err != nil {
		t.Fatal(err)
	}

	return s.Remaining
}

func (f fixture) spendAll(t *testing.T, u user.User) {
	t.Helper()

	if _, err := f.pool.Exec(t.Context(), `INSERT INTO credit_usage (user_id, window_started_at, credits_used)
		VALUES ($1, now(), $2)
		ON CONFLICT (user_id) DO UPDATE SET credits_used = excluded.credits_used`, u.ID, usage.Allowance(u.Plan)); err != nil {
		t.Fatal(err)
	}
}

func (f fixture) history(t *testing.T, u user.User, chatID uuid.UUID) []string {
	t.Helper()

	messages, err := f.chats.Messages(t.Context(), u, chatID)
	if err != nil {
		t.Fatal(err)
	}

	lines := make([]string, len(messages))
	for i, m := range messages {
		lines[i] = string(m.Role) + ": " + m.Content
	}

	return lines
}

func (f fixture) count(t *testing.T, sql string, args ...any) int {
	t.Helper()

	var n int
	if err := f.pool.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}

	return n
}

func TestStartCreatesAWorkspaceWithItsChatAndFirstMessageForOneCredit(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)

	w := f.start(t, u, "How do binary search trees stay balanced?")

	if w.Name != "How do binary search trees stay balanced?" || w.ChatID == uuid.Nil {
		t.Fatalf("Start = %+v, want a Workspace named after the Message, with a Chat", w)
	}

	if w.NameSource != project.NameDefault {
		t.Fatalf("name source %q, want default", w.NameSource)
	}

	if got, err := f.projects.Get(t.Context(), u.ID, w.ID); err != nil || got.ChatID != w.ChatID {
		t.Fatalf("stored Workspace %+v (%v), want Chat %s", got, err, w.ChatID)
	}

	if got := f.history(t, u, w.ChatID); len(got) != 1 || got[0] != "user: How do binary search trees stay balanced?" {
		t.Fatalf("history %q, want the first Message", got)
	}

	if n := f.remaining(t, u); n != 9 {
		t.Fatalf("%d Credits left, want 9", n)
	}
}

func TestStartCreatesNothingWhenItCannotSpendACredit(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	f.spendAll(t, u)

	if _, err := f.chats.Start(t.Context(), u, "hello", ""); !errors.Is(err, usage.ErrCreditsExhausted) {
		t.Fatalf("Start: %v, want ErrCreditsExhausted", err)
	}

	if n := f.count(t, `SELECT count(*) FROM project_workspaces WHERE user_id = $1`, u.ID); n != 0 {
		t.Fatalf("%d Project Workspaces created without a Credit", n)
	}
}

func TestStartRejectsAnInvalidFirstMessageWithoutSpending(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)

	for _, tt := range []struct {
		content string
		want    error
	}{{"\n\t ", chat.ErrEmptyMessage}, {tooLong(), chat.ErrMessageTooLong}} {
		if _, err := f.chats.Start(t.Context(), u, tt.content, ""); !errors.Is(err, tt.want) {
			t.Errorf("Start(%.20q): %v, want %v", tt.content, err, tt.want)
		}
	}

	if n := f.remaining(t, u); n != 10 {
		t.Fatalf("%d Credits left, want all 10", n)
	}
}

func TestChatsAreInvisibleToOtherUsers(t *testing.T) {
	f := newFixture(t)
	owner, intruder := f.user(t), f.user(t)
	w := f.start(t, owner, "private question")
	answer := f.answer(t, w.ChatID, chat.TypeResult, "private answer")

	attempts := map[string]func() error{
		"Messages": func() error { _, err := f.chats.Messages(t.Context(), intruder, w.ChatID); return err },
		"Send":     func() error { _, err := f.chats.Send(t.Context(), intruder, w.ChatID, "hi", ""); return err },
		"Edit":     func() error { _, err := f.chats.Edit(t.Context(), intruder, w.ChatID, answer, "x", ""); return err },
		"Retry":    func() error { _, err := f.chats.Retry(t.Context(), intruder, w.ChatID, answer, ""); return err },
	}
	for name, attempt := range attempts {
		if err := attempt(); !errors.Is(err, chat.ErrNotFound) {
			t.Errorf("%s by another User: %v, want ErrNotFound", name, err)
		}
	}

	if n := f.remaining(t, intruder); n != 10 {
		t.Errorf("intruder spent %d Credits", 10-n)
	}

	if got := f.history(t, owner, w.ChatID); len(got) != 2 {
		t.Fatalf("owner's history %q changed", got)
	}
}

func TestConcurrentSendsStoreExactlyOneMessagePerCredit(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "first")

	if _, err := f.pool.Exec(
		t.Context(),
		`UPDATE credit_usage SET credits_used = 7 WHERE user_id = $1`,
		u.ID,
	); err != nil {
		t.Fatal(err)
	}

	const senders = 12

	errs := make([]error, senders)

	var wg sync.WaitGroup
	for i := range senders {
		wg.Go(func() { _, errs[i] = f.chats.Send(t.Context(), u, w.ChatID, "again", "") })
	}

	wg.Wait()

	sent := 0

	for i, err := range errs {
		switch {
		case err == nil:
			sent++
		case !errors.Is(err, usage.ErrCreditsExhausted):
			t.Fatalf("send %d: %v", i, err)
		}
	}

	if stored := len(f.history(t, u, w.ChatID)) - 1; sent != 3 || stored != 3 {
		t.Fatalf("%d sends succeeded and %d Messages stored, want 3 of each", sent, stored)
	}
}

func TestHistoryChangesRacingAProjectWorkspaceDeletionNeverDeadlock(t *testing.T) {
	f := newFixture(t)

	for range 30 {
		u := f.user(t)
		doomed, other := f.start(t, u, "doomed"), f.start(t, u, "other")
		first := f.messageIDs(t, u, doomed.ChatID)[0]
		sibling := f.chat(t, doomed.ID)
		start := make(chan struct{})

		var wg sync.WaitGroup

		errs := make(chan error, 16)
		run := func(do func() error) {
			wg.Go(func() {
				<-start

				errs <- do()
			})
		}

		for range 2 {
			run(func() error { _, err := f.chats.Send(t.Context(), u, doomed.ChatID, "x", ""); return err })
			run(func() error { _, err := f.chats.Send(t.Context(), u, other.ChatID, "y", ""); return err })
		}

		run(func() error { _, err := f.chats.Send(t.Context(), u, sibling, "s", ""); return err })
		run(func() error { _, err := f.chats.Edit(t.Context(), u, doomed.ChatID, first, "z", ""); return err })
		run(func() error { _, err := f.projects.Rename(t.Context(), u.ID, doomed.ID, "renamed"); return err })
		run(func() error { _, err := f.chats.Retry(t.Context(), u, doomed.ChatID, first, ""); return err })

		for range 2 {
			run(func() error { _, err := f.chats.Send(t.Context(), u, doomed.ChatID, "k", "dup"); return err })
		}

		run(func() error { return f.projects.Delete(t.Context(), u.ID, doomed.ID) })

		close(start)
		wg.Wait()
		close(errs)

		for err := range errs {
			if err != nil && !errors.Is(err, chat.ErrNotFound) && !errors.Is(err, project.ErrNotFound) {
				t.Fatalf("history change racing a delete: %v", err)
			}
		}

		if n := f.count(t, `SELECT count(*) FROM messages WHERE chat_id = $1`, doomed.ChatID); n != 0 {
			t.Fatalf("%d Messages outlived their deleted Chat", n)
		}
	}
}

func (f fixture) chat(t *testing.T, workspaceID uuid.UUID) uuid.UUID {
	t.Helper()

	var id uuid.UUID
	if err := f.pool.QueryRow(t.Context(), `INSERT INTO chats (project_workspace_id) VALUES ($1) RETURNING id`,
		workspaceID).Scan(&id); err != nil {
		t.Fatal(err)
	}

	if _, err := f.pool.Exec(t.Context(), `INSERT INTO messages (chat_id, position, role, type, content)
		VALUES ($1, 1, 'user', 'result', 'q')`, id); err != nil {
		t.Fatal(err)
	}

	return id
}
