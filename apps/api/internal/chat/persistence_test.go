package chat

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/chat/internal/chatdb"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

type persistenceDirectory struct{}

func (persistenceDirectory) LinkExternalID(context.Context, string, uuid.UUID) error { return nil }
func persistenceFixture(t *testing.T) (*Completion, user.User, uuid.UUID, uuid.NullUUID) {
	t.Helper()
	pool := databasetest.New(t)
	users := user.NewService(pool, persistenceDirectory{}, slog.New(slog.DiscardHandler))

	u, err := users.Provision(t.Context(), "user_"+uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}

	service := NewService(pool, project.NewService(pool), usage.NewService(pool))

	w, err := service.Start(t.Context(), u, "prompt", "")
	if err != nil {
		t.Fatal(err)
	}

	c := NewCompletion(service, nil, nil, time.Second, time.Second)
	if _, err := c.Prepare(t.Context(), u, w.ChatID); err != nil {
		t.Fatal(err)
	}

	var gen uuid.NullUUID
	if err := pool.QueryRow(t.Context(), "SELECT pending_generation_id FROM chats WHERE id=$1", w.ChatID).
		Scan(&gen); err != nil {
		t.Fatal(err)
	}

	return c, u, w.ChatID, gen
}

func TestPersistenceRetriesWholeTransactionWithoutDuplicateCheckpoint(t *testing.T) {
	c, u, id, gen := persistenceFixture(t)

	_, err := c.chats.pool.Exec(t.Context(), `
 CREATE SEQUENCE persistence_attempts;
 CREATE FUNCTION fail_first_writes() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF nextval('persistence_attempts') <= 2 THEN RAISE EXCEPTION 'transient' USING ERRCODE='40001'; END IF; RETURN NEW; END $$;
 CREATE TRIGGER completion_failure BEFORE INSERT ON messages FOR EACH ROW EXECUTE FUNCTION fail_first_writes();`)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	for range 2 {
		saved, err := c.persist(ctx, u.ID, id, gen, "answer", chatdb.MessageTypeResult, "complete", "checkpoint", 1)
		if err != nil || !saved {
			t.Fatalf("save=%v %v", saved, err)
		}
	}

	var answers, checkpoints int
	if err := c.chats.pool.QueryRow(t.Context(), "SELECT count(*) FILTER(WHERE generation_id=$2),count(*) FILTER(WHERE type='summary') FROM messages WHERE chat_id=$1", id, gen).
		Scan(&answers, &checkpoints); err != nil {
		t.Fatal(err)
	}

	status, err := c.chats.credits.Status(t.Context(), u)
	if err != nil || status.Remaining != 9 || answers != 1 || checkpoints != 1 {
		t.Fatalf("answers=%d checkpoints=%d status=%+v %v", answers, checkpoints, status, err)
	}
}

func TestPersistencePermanentFailureAndBudgetKeepClaimConsumed(t *testing.T) {
	for _, code := range []string{"23514", "40001"} {
		t.Run(code, func(t *testing.T) {
			c, u, id, gen := persistenceFixture(t)
			// The SQLSTATE is a test constant, not request input.
			_, err := c.chats.pool.Exec(t.Context(), `CREATE SEQUENCE persistence_attempts;
 CREATE FUNCTION reject_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM nextval('persistence_attempts'); RAISE EXCEPTION 'failure' USING ERRCODE='`+code+`'; END $$;
 CREATE TRIGGER completion_failure BEFORE INSERT ON messages FOR EACH ROW EXECUTE FUNCTION reject_write();`)
			if err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()

			saved, err := c.persist(ctx, u.ID, id, gen, "answer", chatdb.MessageTypeResult, "complete", "", 0)
			if saved || err == nil {
				t.Fatal("reported a failed save as successful")
			}

			var attempts int
			if err := c.chats.pool.QueryRow(t.Context(), "SELECT last_value FROM persistence_attempts").
				Scan(&attempts); err != nil {
				t.Fatal(err)
			}

			if code == "23514" && attempts != 1 {
				t.Fatal("retried permanent failure")
			}

			if _, err := c.Prepare(t.Context(), u, id); !errors.Is(err, ErrNoGeneration) {
				t.Fatalf("claim released: %v", err)
			}

			var prompt uuid.UUID
			if err := c.chats.pool.QueryRow(t.Context(), "SELECT id FROM messages WHERE chat_id=$1", id).
				Scan(&prompt); err != nil {
				t.Fatal(err)
			}

			if _, err := c.chats.Retry(t.Context(), u, id, prompt, ""); err != nil {
				t.Fatal(err)
			}

			if _, err := c.Prepare(t.Context(), u, id); err != nil {
				t.Fatalf("explicit paid retry locked: %v", err)
			}
		})
	}
}

type lostCommitConn struct {
	net.Conn
	drop     *atomic.Bool
	awaiting bool
}

func (c *lostCommitConn) Write(p []byte) (int, error) {
	if bytes.Contains(bytes.ToLower(p), []byte("commit")) && c.drop.CompareAndSwap(false, true) {
		c.awaiting = true
	}

	return c.Conn.Write(p)
}

func (c *lostCommitConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if c.awaiting && n > 0 {
		c.awaiting = false
		return 0, io.EOF
	}

	return n, err
}

func TestPersistenceReconcilesLostCommitAcknowledgement(t *testing.T) {
	c, u, id, gen := persistenceFixture(t)
	cfg := c.chats.pool.Config()

	var dropped atomic.Bool

	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		var dialer net.Dialer

		conn, err := dialer.DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}

		return &lostCommitConn{Conn: conn, drop: &dropped}, nil
	}

	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	c.chats.pool = pool
	c.chats.queries = chatdb.New(pool)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	saved, err := c.persist(ctx, u.ID, id, gen, "answer", chatdb.MessageTypeResult, "complete", "checkpoint", 1)
	if err != nil || !saved || !dropped.Load() {
		t.Fatalf("ambiguous commit: saved=%v dropped=%v err=%v", saved, dropped.Load(), err)
	}

	var count int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM messages WHERE chat_id=$1", id).
		Scan(&count); err != nil {
		t.Fatal(err)
	}

	if count != 3 {
		t.Fatalf("duplicate or missing transaction: %d", count)
	}
}
