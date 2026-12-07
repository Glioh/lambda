package database_test

// Schema tests use plain SQL: they verify the migrations themselves, and each domain's
// generated queries are private to that domain (ARCHITECTURE.md §7). Query behaviour is
// tested in the owning domain.

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/database"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
)

func TestMigrationsApplyRollBackAndReapplyOnEmptyDatabase(t *testing.T) {
	pool := databasetest.NewEmpty(t)
	ctx := t.Context()
	if err := database.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	if err := database.Reset(ctx, pool); err != nil {
		t.Fatal(err)
	}

	if n := count(
		t,
		pool,
		`SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'goose_db_version'`,
	); n != 0 {
		t.Fatalf("rollback left %d tables", n)
	}

	if n := count(
		t,
		pool,
		`SELECT count(*) FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace WHERE n.nspname = 'public' AND t.typtype = 'e'`,
	); n != 0 {
		t.Fatalf("rollback left %d enum types", n)
	}

	if n := count(
		t,
		pool,
		`SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = 'public'`,
	); n != 0 {
		t.Fatalf("rollback left %d functions", n)
	}

	if err := database.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
}

// queryRower is satisfied by *pgxpool.Pool and pgx.Tx.
type queryRower interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func insert(t *testing.T, db queryRower, query string, args ...any) uuid.UUID {
	t.Helper()

	var id uuid.UUID
	if err := db.QueryRow(t.Context(), query, args...).Scan(&id); err != nil {
		t.Fatal(err)
	}

	return id
}

func createUser(t *testing.T, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()

	return insert(
		t,
		pool,
		`INSERT INTO users (workos_user_id) VALUES ($1) RETURNING id`,
		"user_"+uuid.NewString(),
	)
}

func pendingAttachment(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) uuid.UUID {
	t.Helper()

	id := uuid.New()

	return insert(t, pool, `INSERT INTO attachments (id, user_id, object_key, mime_type, byte_size)
		VALUES ($1, $2, $3, 'image/png', 1024) RETURNING id`, id, userID, "u/"+userID.String()+"/"+id.String())
}

// workspace is one Project Workspace with a Chat, two Messages, and a sent Attachment.
type workspace struct {
	id, chatID, attachmentID uuid.UUID
	messageIDs               []uuid.UUID
}

func seedWorkspace(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID, name string) workspace {
	t.Helper()

	w := workspace{
		id: insert(
			t,
			pool,
			`INSERT INTO project_workspaces (user_id, name) VALUES ($1, $2) RETURNING id`,
			userID,
			name,
		),
	}
	w.chatID = insert(
		t,
		pool,
		`INSERT INTO chats (project_workspace_id) VALUES ($1) RETURNING id`,
		w.id,
	)
	for _, role := range []string{"user", "assistant"} {
		w.messageIDs = append(w.messageIDs, insert(
			t,
			pool,
			`INSERT INTO messages (chat_id, role, type, content) VALUES ($1, $2, 'result', $3) RETURNING id`,
			w.chatID,
			role,
			name,
		))
	}

	w.attachmentID = pendingAttachment(t, pool, userID)
	if _, err := pool.Exec(
		t.Context(),
		`UPDATE attachments SET status = 'ready', width = 64, height = 32, message_id = $2 WHERE id = $1`,
		w.attachmentID,
		w.messageIDs[0],
	); err != nil {
		t.Fatal(err)
	}

	return w
}

func count(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()

	var n int
	if err := pool.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}

	return n
}

func TestDeletingProjectWorkspaceCascadesToItsChatsMessagesAndAttachments(t *testing.T) {
	pool := databasetest.New(t)
	owner := createUser(t, pool)
	deleted := seedWorkspace(t, pool, owner, "deleted")
	kept := seedWorkspace(t, pool, owner, "kept")
	unsent := pendingAttachment(t, pool, owner)

	if _, err := pool.Exec(
		t.Context(),
		`DELETE FROM project_workspaces WHERE id = $1`,
		deleted.id,
	); err != nil {
		t.Fatal(err)
	}

	if n := count(
		t,
		pool,
		`SELECT count(*) FROM chats WHERE project_workspace_id = $1`,
		deleted.id,
	); n != 0 {
		t.Errorf("%d Chats survived", n)
	}

	if n := count(
		t,
		pool,
		`SELECT count(*) FROM messages WHERE chat_id = $1`,
		deleted.chatID,
	); n != 0 {
		t.Errorf("%d Messages survived", n)
	}

	if n := count(
		t,
		pool,
		`SELECT count(*) FROM attachments WHERE id = $1`,
		deleted.attachmentID,
	); n != 0 {
		t.Errorf("sent Attachment survived")
	}

	if n := count(
		t,
		pool,
		`SELECT count(*) FROM messages WHERE chat_id = $1`,
		kept.chatID,
	); n != 2 {
		t.Errorf("other Project Workspace has %d Messages, want 2", n)
	}

	if n := count(
		t,
		pool,
		`SELECT count(*) FROM attachments WHERE id = ANY($1)`,
		[]uuid.UUID{kept.attachmentID, unsent},
	); n != 2 {
		t.Errorf("%d of the other Attachments survived, want 2", n)
	}
}

func TestDeletingUserCascadesToEverythingTheyOwn(t *testing.T) {
	pool := databasetest.New(t)
	ctx := t.Context()
	user := createUser(t, pool)
	seedWorkspace(t, pool, user, "owned")
	pendingAttachment(t, pool, user)

	if _, err := pool.Exec(
		ctx,
		`INSERT INTO credit_usage (user_id, window_started_at, credits_used) VALUES ($1, now(), 1)`,
		user,
	); err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, user); err != nil {
		t.Fatal(err)
	}

	for _, table := range []string{"project_workspaces", "chats", "messages", "attachments", "credit_usage"} {
		if n := count(t, pool, `SELECT count(*) FROM `+table); n != 0 {
			t.Errorf("%s has %d rows after deleting the User", table, n)
		}
	}
}

func TestSchemaRejectsInvalidRows(t *testing.T) {
	pool := databasetest.New(t)
	user := createUser(t, pool)
	w := seedWorkspace(t, pool, user, "owned")
	pending := pendingAttachment(t, pool, user)
	otherUser := createUser(t, pool)

	other := seedWorkspace(t, pool, otherUser, "other")

	var workosUserID string
	if err := pool.QueryRow(t.Context(), `SELECT workos_user_id FROM users WHERE id = $1`, user).
		Scan(&workosUserID); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name, code, sql string
		args            []any
	}{
		{
			"Chat without a Project Workspace",
			"23503",
			`INSERT INTO chats (project_workspace_id) VALUES ($1)`,
			[]any{uuid.New()},
		},
		{
			"Message without a Chat",
			"23503",
			`INSERT INTO messages (chat_id, role, type, content) VALUES ($1, 'user', 'result', '')`,
			[]any{uuid.New()},
		},
		{
			"Chat moved to no Project Workspace",
			"23502",
			`UPDATE chats SET project_workspace_id = NULL WHERE id = $1`,
			[]any{w.chatID},
		},
		{
			"pending Attachment linked to a Message",
			"23514",
			`UPDATE attachments SET message_id = $2 WHERE id = $1`,
			[]any{pending, w.messageIDs[0]},
		},
		{
			"ready Attachment without dimensions",
			"23514",
			`UPDATE attachments SET status = 'ready' WHERE id = $1`,
			[]any{pending},
		},
		{
			"unsupported Attachment type",
			"23514",
			`UPDATE attachments SET mime_type = 'image/gif' WHERE id = $1`,
			[]any{pending},
		},
		{
			"duplicate Attachment object key",
			"23505",
			`UPDATE attachments SET object_key = (SELECT object_key FROM attachments WHERE id = $2) WHERE id = $1`,
			[]any{pending, w.attachmentID},
		},
		{
			"duplicate WorkOS user",
			"23505",
			`INSERT INTO users (workos_user_id) VALUES ($1)`,
			[]any{workosUserID},
		},
		{
			"duplicate Credit usage row",
			"23505",
			`INSERT INTO credit_usage (user_id, window_started_at, credits_used) VALUES ($1, now(), 0), ($1, now(), 0)`,
			[]any{user},
		},
		{
			"negative Credits used",
			"23514",
			`INSERT INTO credit_usage (user_id, window_started_at, credits_used) VALUES ($1, now(), -1)`,
			[]any{user},
		},

		// User identity and Plan.
		{
			"User without a WorkOS user",
			"23502",
			`INSERT INTO users (workos_user_id) VALUES (NULL)`,
			nil,
		},
		{"empty WorkOS user ID", "23514", `INSERT INTO users (workos_user_id) VALUES ('')`, nil},
		{
			"unknown Plan",
			"22P02",
			`INSERT INTO users (workos_user_id, plan) VALUES ($1, 'enterprise')`,
			[]any{"user_" + uuid.NewString()},
		},
		{"User without a Plan", "23502", `UPDATE users SET plan = NULL WHERE id = $1`, []any{user}},
		{
			"changed User ID",
			"23514",
			`UPDATE users SET id = $2 WHERE id = $1`,
			[]any{createUser(t, pool), uuid.New()},
		},
		{
			"changed WorkOS user ID",
			"23514",
			`UPDATE users SET workos_user_id = $2 WHERE id = $1`,
			[]any{user, "user_" + uuid.NewString()},
		},
		{
			"empty WorkOS external_id conflict",
			"23514",
			`UPDATE users SET workos_external_id_conflict = '' WHERE id = $1`,
			[]any{user},
		},
		{
			"WorkOS external_id both synced and in conflict",
			"23514",
			`UPDATE users SET workos_external_id_synced_at = now(), workos_external_id_conflict = 'legacy-id' WHERE id = $1`,
			[]any{user},
		},

		// Ownership chain.
		{
			"Project Workspace without a User",
			"23503",
			`INSERT INTO project_workspaces (user_id, name) VALUES ($1, '')`,
			[]any{uuid.New()},
		},
		{
			"Project Workspace moved to another User",
			"23514",
			`UPDATE project_workspaces SET user_id = $2 WHERE id = $1`,
			[]any{w.id, otherUser},
		},
		{
			"Chat moved to another Project Workspace",
			"23514",
			`UPDATE chats SET project_workspace_id = $2 WHERE id = $1`,
			[]any{w.chatID, other.id},
		},
		{
			"Message moved to another Chat",
			"23514",
			`UPDATE messages SET chat_id = $2 WHERE id = $1`,
			[]any{w.messageIDs[0], other.chatID},
		},
		{
			"Attachment moved to another User",
			"23514",
			`UPDATE attachments SET user_id = $2 WHERE id = $1`,
			[]any{pending, otherUser},
		},
		{
			"Attachment linked to another User's Message",
			"23514",
			`UPDATE attachments SET message_id = $2 WHERE id = $1`,
			[]any{w.attachmentID, other.messageIDs[0]},
		},
		{
			"Attachment created on another User's Message",
			"23514",
			`INSERT INTO attachments (user_id, message_id, status, object_key, mime_type, byte_size, width, height)
			VALUES ($1, $2, 'ready', $3, 'image/png', 1, 1, 1)`,
			[]any{user, other.messageIDs[0], "u/" + uuid.NewString()},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := pool.Exec(t.Context(), c.sql, c.args...)
			if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != c.code {
				t.Fatalf("want SQLSTATE %s, got %v", c.code, err)
			}
		})
	}
}

func TestSchemaAllowsUpdatesThatKeepOwnership(t *testing.T) {
	pool := databasetest.New(t)
	user := createUser(t, pool)

	w := seedWorkspace(t, pool, user, "owned")
	pending := pendingAttachment(t, pool, user)
	if _, err := pool.Exec(
		t.Context(),
		`UPDATE attachments SET status = 'ready', width = 1, height = 1 WHERE id = $1`,
		pending,
	); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		name, sql string
		args      []any
	}{
		{"change Plan", `UPDATE users SET plan = 'pro' WHERE id = $1`, []any{user}},
		{"record a WorkOS external_id conflict", `UPDATE users SET workos_external_id_conflict = 'legacy-id' WHERE id = $1`, []any{createUser(t, pool)}},
		{"mark the WorkOS external_id synced", `UPDATE users SET workos_external_id_synced_at = now() WHERE id = $1`, []any{user}},
		{"rename Project Workspace", `UPDATE project_workspaces SET name = 'renamed', user_id = user_id WHERE id = $1`, []any{w.id}},
		{"touch Chat", `UPDATE chats SET updated_at = now(), project_workspace_id = project_workspace_id WHERE id = $1`, []any{w.chatID}},
		{"edit Message", `UPDATE messages SET content = 'edited', chat_id = chat_id WHERE id = $1`, []any{w.messageIDs[0]}},
		{"link Attachment to own Message", `UPDATE attachments SET message_id = $2 WHERE id = $1`, []any{pending, w.messageIDs[1]}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := pool.Exec(t.Context(), c.sql, c.args...); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMessagesInOneTransactionKeepCreationOrder(t *testing.T) {
	pool := databasetest.New(t)
	ctx := t.Context()
	w := seedWorkspace(t, pool, createUser(t, pool), "owned")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = tx.Rollback(context.Background()) }()

	var ids []uuid.UUID
	for range 5 {
		ids = append(
			ids,
			insert(
				t,
				tx,
				`INSERT INTO messages (chat_id, role, type, content) VALUES ($1, 'user', 'result', '') RETURNING id`,
				w.chatID,
			),
		)
	}

	var ordered []uuid.UUID

	result, err := tx.Query(
		ctx,
		`SELECT id FROM messages WHERE id = ANY($1) ORDER BY created_at, id`,
		ids,
	)
	if err != nil {
		t.Fatal(err)
	}

	for result.Next() {
		var id uuid.UUID
		if err := result.Scan(&id); err != nil {
			t.Fatal(err)
		}

		ordered = append(ordered, id)
	}

	if err := result.Err(); err != nil {
		t.Fatal(err)
	}

	for i := range ids {
		if ordered[i] != ids[i] {
			t.Fatalf("Messages ordered %v, created %v", ordered, ids)
		}
	}
}
