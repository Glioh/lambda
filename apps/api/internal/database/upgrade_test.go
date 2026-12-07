package database_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/Glioh/lambda/apps/api/internal/database"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/migrations"
)

func TestUpgradeFromTitleFinalizedAndTimestampOrder(t *testing.T) {
	pool := databasetest.NewEmpty(t)
	ctx := t.Context()

	provider, err := goose.NewProvider(goose.DialectPostgres, stdlib.OpenDBFromPool(pool), migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = provider.Close() }()

	if _, err := provider.UpTo(ctx, 3); err != nil {
		t.Fatal(err)
	}

	user := createUser(t, pool)
	finalized := insert(t, pool, `INSERT INTO project_workspaces (user_id, name, title_finalized)
		VALUES ($1, 'titled', true) RETURNING id`, user)
	pending := insert(
		t,
		pool,
		`INSERT INTO project_workspaces (user_id, name) VALUES ($1, 'pending') RETURNING id`,
		user,
	)
	chat := insert(t, pool, `INSERT INTO chats (project_workspace_id) VALUES ($1) RETURNING id`, finalized)

	for _, m := range []struct{ content, at string }{
		{"second", "2030-01-01T00:00:02Z"},
		{"first", "2030-01-01T00:00:01Z"},
		{"third", "2030-01-01T00:00:03Z"},
	} {
		insert(t, pool, `INSERT INTO messages (chat_id, role, type, content, created_at)
			VALUES ($1, 'user', 'result', $2, $3) RETURNING id`, chat, m.content, m.at)
	}

	if err := database.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	for id, want := range map[any]string{finalized: "generated", pending: "default"} {
		var source string
		if err := pool.QueryRow(ctx, `SELECT name_source FROM project_workspaces WHERE id = $1`, id).
			Scan(&source); err != nil || source != want {
			t.Errorf("name_source %q (%v), want %q", source, err, want)
		}
	}

	rows, _ := pool.Query(ctx, `SELECT content FROM messages WHERE chat_id = $1 ORDER BY position`, chat)

	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(got, []string{"first", "second", "third"}) {
		t.Fatalf("Messages by position %q (%v), want them in time order", got, err)
	}
}
