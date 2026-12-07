package chat_test

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/usage"
)

func TestARepeatedSendWithTheSameKeyStoresAndChargesOnce(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "first")

	first, err := f.chats.Send(t.Context(), u, w.ChatID, "again", "key-1")
	if err != nil {
		t.Fatal(err)
	}

	repeat, err := f.chats.Send(t.Context(), u, w.ChatID, "again", "key-1")
	if err != nil {
		t.Fatal(err)
	}

	if repeat.ID != first.ID || !repeat.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("repeat returned %+v, want the first Message %+v", repeat, first)
	}

	if got := f.history(t, u, w.ChatID); len(got) != 2 {
		t.Fatalf("history %q, want one sent Message", got)
	}

	if n := f.remaining(t, u); n != 8 {
		t.Fatalf("%d Credits left, want 8", n)
	}
}

func TestConcurrentRequestsWithOneKeyRunOnce(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "first")

	const callers = 10

	ids := make([]uuid.UUID, callers)
	errs := make([]error, callers)
	start := make(chan struct{})

	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() {
			<-start

			var m chat.Message

			m, errs[i] = f.chats.Send(t.Context(), u, w.ChatID, "once", "same-key")
			ids[i] = m.ID
		})
	}

	close(start)
	wg.Wait()

	for i := range callers {
		if errs[i] != nil || ids[i] != ids[0] {
			t.Fatalf("caller %d: Message %s, error %v; want Message %s", i, ids[i], errs[i], ids[0])
		}
	}

	if got := f.history(t, u, w.ChatID); len(got) != 2 || f.remaining(t, u) != 8 {
		t.Fatalf("history %q and %d Credits left, want one Message and one Credit spent", got, f.remaining(t, u))
	}
}

func TestEveryOperationReplaysItsFirstResult(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)

	started, err := f.chats.Start(t.Context(), u, "question", "start-key")
	if err != nil {
		t.Fatal(err)
	}

	again, err := f.chats.Start(t.Context(), u, "question", "start-key")
	if err != nil || again.ID != started.ID || again.ChatID != started.ChatID || again.Name != started.Name ||
		!again.CreatedAt.Equal(started.CreatedAt) || !again.UpdatedAt.Equal(started.UpdatedAt) {
		t.Fatalf("repeated Start = %+v, %v; want %+v", again, err, started)
	}

	first := f.messageIDs(t, u, started.ChatID)[0]
	f.answer(t, started.ChatID, chat.TypeResult, "answer")

	edited, err := f.chats.Edit(t.Context(), u, started.ChatID, first, "better", "edit-key")
	if err != nil {
		t.Fatal(err)
	}

	f.answer(t, started.ChatID, chat.TypeResult, "new answer")

	if again, err := f.chats.Edit(
		t.Context(),
		u,
		started.ChatID,
		first,
		"better",
		"edit-key",
	); err != nil ||
		again != edited {
		t.Fatalf("repeated Edit = %+v, %v; want %+v", again, err, edited)
	}

	retried, err := f.chats.Retry(t.Context(), u, started.ChatID, first, "retry-key")
	if err != nil {
		t.Fatal(err)
	}

	f.answer(t, started.ChatID, chat.TypeResult, "third answer")

	if again, err := f.chats.Retry(t.Context(), u, started.ChatID, first, "retry-key"); err != nil || again != retried {
		t.Fatalf("repeated Retry = %+v, %v; want %+v", again, err, retried)
	}

	want := []string{"user: better", "assistant: third answer"}
	if got := f.history(t, u, started.ChatID); !slices.Equal(got, want) {
		t.Fatalf("history %q, want %q", got, want)
	}

	if n := f.count(t, `SELECT count(*) FROM project_workspaces WHERE user_id = $1`, u.ID); n != 1 {
		t.Fatalf("%d Project Workspaces, want 1", n)
	}

	if n := f.remaining(t, u); n != 7 {
		t.Fatalf("%d Credits left, want 7 for start, edit and retry", n)
	}
}

func TestRetryWithoutAKeyAsksAgainEachTime(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "question")
	first := f.messageIDs(t, u, w.ChatID)[0]

	for range 2 {
		f.answer(t, w.ChatID, chat.TypeResult, "answer")

		if _, err := f.chats.Retry(t.Context(), u, w.ChatID, first, ""); err != nil {
			t.Fatal(err)
		}
	}

	if n := f.remaining(t, u); n != 7 {
		t.Fatalf("%d Credits left, want 7: each retry without a key is a new request", n)
	}
}

func TestAKeyCannotBeReusedForADifferentRequest(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "first")
	other := f.start(t, u, "second Chat")

	if _, err := f.chats.Send(t.Context(), u, w.ChatID, "hello", "key"); err != nil {
		t.Fatal(err)
	}

	for name, attempt := range map[string]func() error{
		"other content": func() error { _, err := f.chats.Send(t.Context(), u, w.ChatID, "different", "key"); return err },
		"other Chat":    func() error { _, err := f.chats.Send(t.Context(), u, other.ChatID, "hello", "key"); return err },
		"other operation": func() error {
			_, err := f.chats.Retry(t.Context(), u, w.ChatID, f.messageIDs(t, u, w.ChatID)[0], "key")
			return err
		},
	} {
		if err := attempt(); !errors.Is(err, chat.ErrRequestKeyReused) {
			t.Errorf("%s: %v, want ErrRequestKeyReused", name, err)
		}
	}

	if n := f.remaining(t, u); n != 7 {
		t.Fatalf("%d Credits left, want 7: rejected reuses are free", n)
	}
}

func TestKeysBelongToOneUser(t *testing.T) {
	f := newFixture(t)
	alice, bob := f.user(t), f.user(t)
	aliceChat, bobChat := f.start(t, alice, "a"), f.start(t, bob, "b")

	if _, err := f.chats.Send(t.Context(), alice, aliceChat.ChatID, "hi", "shared-key"); err != nil {
		t.Fatal(err)
	}

	m, err := f.chats.Send(t.Context(), bob, bobChat.ChatID, "hi", "shared-key")
	if err != nil || m.ID == uuid.Nil {
		t.Fatalf("Bob's request with Alice's key: %+v, %v; want it run as his own", m, err)
	}

	if got := f.history(t, bob, bobChat.ChatID); len(got) != 2 {
		t.Fatalf("Bob's history %q, want his Message stored", got)
	}
}

func TestAFailedRequestCanBeRetriedWithTheSameKey(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "first")
	f.spendAll(t, u)

	if _, err := f.chats.Send(t.Context(), u, w.ChatID, "again", "key"); !errors.Is(err, usage.ErrCreditsExhausted) {
		t.Fatalf("Send: %v, want ErrCreditsExhausted", err)
	}

	if _, err := f.pool.Exec(
		t.Context(),
		`UPDATE credit_usage SET credits_used = 0 WHERE user_id = $1`,
		u.ID,
	); err != nil {
		t.Fatal(err)
	}

	if _, err := f.chats.Send(t.Context(), u, w.ChatID, "again", "key"); err != nil {
		t.Fatalf("retry after the failure rolled back: %v", err)
	}

	if got := f.history(t, u, w.ChatID); len(got) != 2 {
		t.Fatalf("history %q, want the retried Message", got)
	}
}

func TestAnExpiredKeyRunsTheRequestAgain(t *testing.T) {
	f := newFixture(t)
	u, other := f.user(t), f.user(t)
	w := f.start(t, u, "first")

	if _, err := f.pool.Exec(t.Context(), `INSERT INTO chat_requests (user_id, idempotency_key, fingerprint, created_at)
		SELECT $1, 'old-' || g, sha256(g::text::bytea), now() - interval '26 hours'
		FROM generate_series(1, 100) g`, other.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := f.chats.Send(t.Context(), u, w.ChatID, "again", "old-key"); err != nil {
		t.Fatal(err)
	}

	if _, err := f.pool.Exec(t.Context(), `UPDATE chat_requests SET created_at = now() - interval '25 hours'
		WHERE user_id = $1`, u.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := f.chats.Send(t.Context(), u, w.ChatID, "again", "old-key"); err != nil {
		t.Fatal(err)
	}

	if got := f.history(t, u, w.ChatID); len(got) != 3 {
		t.Fatalf("history %q, want the expired key's request run again", got)
	}

	if n := f.count(t, `SELECT count(*) FROM chat_requests WHERE user_id = $1`, u.ID); n != 1 {
		t.Fatalf("%d stored requests, want only the new one", n)
	}
}

func TestExpiredKeysOfInactiveUsersAreDeletedInBoundedBatches(t *testing.T) {
	f := newFixture(t)
	inactive, active := f.user(t), f.user(t)
	w := f.start(t, active, "first")

	if _, err := f.pool.Exec(t.Context(), `INSERT INTO chat_requests (user_id, idempotency_key, fingerprint, created_at)
		SELECT $1, 'old-' || g, sha256(g::text::bytea), now() - interval '25 hours' - g * interval '1 second'
		FROM generate_series(1, 150) g`, inactive.ID); err != nil {
		t.Fatal(err)
	}

	f.sendKeyed(t, active, w.ChatID, "one", "k1")

	if n := f.count(t, `SELECT count(*) FROM chat_requests WHERE user_id = $1`, inactive.ID); n != 50 {
		t.Fatalf("%d of the inactive User's expired records left after one request, want 50", n)
	}

	f.sendKeyed(t, active, w.ChatID, "two", "k2")

	if n := f.count(t, `SELECT count(*) FROM chat_requests WHERE user_id = $1`, inactive.ID); n != 0 {
		t.Fatalf("%d expired records left after two requests, want 0", n)
	}
}

func TestDeletingAProjectWorkspaceDeletesItsStoredResults(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "first")

	f.sendKeyed(t, u, w.ChatID, "private", "key")

	if err := f.projects.Delete(t.Context(), u.ID, w.ID); err != nil {
		t.Fatal(err)
	}

	if n := f.count(t, `SELECT count(*) FROM chat_requests WHERE user_id = $1`, u.ID); n != 0 {
		t.Fatalf("%d stored results outlived their Chat", n)
	}

	if _, err := f.chats.Send(t.Context(), u, w.ChatID, "private", "key"); !errors.Is(err, chat.ErrNotFound) {
		t.Fatalf("repeat after the delete: %v, want ErrNotFound rather than a replay of deleted content", err)
	}
}

func TestInvalidKeysAreRejectedBeforeAnythingRuns(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "first")

	for _, key := range []string{"has space", strings.Repeat("k", 256), "caf\xc3\xa9", "\xff", "tab\t", "line\n"} {
		if _, err := f.chats.Send(t.Context(), u, w.ChatID, "x", key); !errors.Is(err, chat.ErrInvalidRequestKey) {
			t.Errorf("key %q: %v, want ErrInvalidRequestKey", key, err)
		}
	}

	if _, err := f.chats.Send(t.Context(), u, w.ChatID, "x", strings.Repeat("~", 255)); err != nil {
		t.Fatalf("255-character key: %v", err)
	}

	if n := f.remaining(t, u); n != 8 {
		t.Fatalf("%d Credits left, want 8: only the valid request ran", n)
	}
}

func TestARepeatGivesUpWhenTheFirstRequestHoldsItsKeyTooLong(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "first")

	first, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(t.Context()) }()

	if _, err := first.Exec(t.Context(), `INSERT INTO chat_requests (user_id, idempotency_key, fingerprint)
		VALUES ($1, 'slow', sha256('x'))`, u.ID); err != nil {
		t.Fatal(err)
	}

	start := time.Now()

	_, err = f.chats.Send(t.Context(), u, w.ChatID, "again", "slow")
	elapsed := time.Since(start)
	if !errors.Is(err, chat.ErrRequestInProgress) || elapsed < 2*time.Second || elapsed > 8*time.Second {
		t.Fatalf("repeat: %v after %s, want ErrRequestInProgress after about 3s", err, elapsed)
	}
}

func TestOnlyTheKeyWaitIsBounded(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "first")

	holder, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if _, err := holder.Exec(t.Context(), `SELECT 1 FROM chats WHERE id = $1 FOR UPDATE`, w.ChatID); err != nil {
		t.Fatal(err)
	}

	go func() {
		time.Sleep(4 * time.Second)

		_ = holder.Rollback(t.Context())
	}()

	if _, err := f.chats.Send(t.Context(), u, w.ChatID, "after the wait", "fresh-key"); err != nil {
		t.Fatalf("keyed send waiting on the Chat lock: %v, want it to wait as an unkeyed send does", err)
	}
}

func TestAnExpiredKeyRacingItsChatsDeletionDoesNotDeadlock(t *testing.T) {
	f := newFixture(t)
	u, other := f.user(t), f.user(t)
	w := f.start(t, u, "first")
	f.sendKeyed(t, u, w.ChatID, "again", "old-key")

	if _, err := f.pool.Exec(t.Context(), `UPDATE chat_requests SET created_at = now() - interval '25 hours'
		WHERE user_id = $1`, u.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := f.pool.Exec(t.Context(), `INSERT INTO chat_requests (user_id, idempotency_key, fingerprint, created_at)
		SELECT $1, 'old-' || g, sha256(g::text::bytea), now() - interval '26 hours'
		FROM generate_series(1, 100) g`, other.ID); err != nil {
		t.Fatal(err)
	}

	deleter, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deleter.Rollback(t.Context()) }()

	if _, err := deleter.Exec(
		t.Context(),
		`SELECT 1 FROM project_workspaces WHERE id = $1 FOR UPDATE`,
		w.ID,
	); err != nil {
		t.Fatal(err)
	}

	sent := make(chan error, 1)

	go func() {
		_, err := f.chats.Send(t.Context(), u, w.ChatID, "again", "old-key")
		sent <- err
	}()

	databasetest.WaitUntilBlockedBy(t, f.pool, deleter)

	_, deleteErr := deleter.Exec(
		t.Context(),
		`DELETE FROM project_workspaces WHERE id = $1 AND user_id = $2`,
		w.ID,
		u.ID,
	)
	if deleteErr == nil {
		deleteErr = deleter.Commit(t.Context())
	} else {
		_ = deleter.Rollback(t.Context())
	}

	sendErr := <-sent

	if deleteErr != nil || !errors.Is(sendErr, chat.ErrNotFound) {
		t.Fatalf("delete: %v; send: %v; want the delete to finish and the send to find no Chat", deleteErr, sendErr)
	}
}
