package secrets_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/secrets"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

const github = secrets.PurposeGitHubMCP

type directory struct{}

func (directory) LinkExternalID(context.Context, string, uuid.UUID) error { return nil }

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

type fixture struct {
	pool     *pgxpool.Pool
	users    *user.Service
	projects *project.Service
	chats    *chat.Service
	runs     *agent.Service
	keys     map[string][]byte
	logs     *syncBuffer
	svc      *secrets.Service
}

func newFixture(tb testing.TB) *fixture {
	tb.Helper()

	pool := databasetest.New(tb)
	projects := project.NewService(pool)
	chats := chat.NewService(pool, projects, usage.NewService(pool))
	f := &fixture{
		pool: pool, users: user.NewService(pool, directory{}, slog.New(slog.DiscardHandler)),
		projects: projects, chats: chats, runs: agent.NewService(pool, chats),
		keys: map[string][]byte{}, logs: &syncBuffer{},
	}
	f.svc = f.service(tb, "k1", "k1")

	return f
}

// service builds a Service over the fixture's keys (created on first use) with the given ring.
func (f *fixture) service(tb testing.TB, active string, ids ...string) *secrets.Service {
	tb.Helper()

	ring := make(map[string][]byte, len(ids))

	for _, id := range ids {
		if f.keys[id] == nil {
			key := make([]byte, 32)
			if _, err := rand.Read(key); err != nil {
				tb.Fatal(err)
			}

			f.keys[id] = key
		}

		ring[id] = f.keys[id]
	}

	keyring, err := secrets.NewKeyring(active, ring)
	if err != nil {
		tb.Fatal(err)
	}

	return secrets.NewService(f.pool, keyring, slog.New(slog.NewJSONHandler(f.logs, nil)))
}

func (f *fixture) newUser(tb testing.TB) user.User {
	tb.Helper()

	u, err := f.users.Provision(tb.Context(), "secrets_"+uuid.NewString())
	if err != nil {
		tb.Fatal(err)
	}

	return u
}

// newRun starts a running agent run in a new Chat; it returns the run and its Workspace ID.
func (f *fixture) newRun(tb testing.TB, u user.User) (agent.Run, uuid.UUID) {
	tb.Helper()

	ctx := tb.Context()

	w, err := f.chats.Start(ctx, u, "prompt", "")
	if err != nil {
		tb.Fatal(err)
	}

	if _, err := f.pool.Exec(ctx, `UPDATE chats SET pending_generation_id = NULL WHERE id = $1`, w.ChatID); err != nil {
		tb.Fatal(err)
	}

	run, _, err := f.runs.Start(ctx, u, w.ChatID, "key-"+uuid.NewString(), "mock-v1", []byte(`{"task":"x"}`))
	if err != nil {
		tb.Fatal(err)
	}

	return run, w.ID
}

func (*fixture) put(tb testing.TB, svc *secrets.Service, userID uuid.UUID, value string) secrets.Metadata {
	tb.Helper()

	m, err := svc.Put(tb.Context(), userID, github, value)
	if err != nil {
		tb.Fatal(err)
	}

	return m
}

func (f *fixture) count(tb testing.TB, query string, args ...any) int {
	tb.Helper()

	var n int
	if err := f.pool.QueryRow(tb.Context(), query, args...).Scan(&n); err != nil {
		tb.Fatal(err)
	}

	return n
}

// rows renders every secret table row as text for canary scans.
func (f *fixture) rows(tb testing.TB) string {
	tb.Helper()

	var b strings.Builder

	for _, table := range []string{"user_secrets", "secret_access_events", "agent_runs", "agent_attempts"} {
		var text string
		if err := f.pool.QueryRow(
			tb.Context(), `SELECT coalesce(string_agg(t::text, E'\n'), '') FROM `+table+` t`,
		).Scan(&text); err != nil {
			tb.Fatal(err)
		}

		b.WriteString(text)
	}

	return b.String()
}

func canary() string { return "ghp_canary_" + strings.ReplaceAll(uuid.NewString(), "-", "") }
