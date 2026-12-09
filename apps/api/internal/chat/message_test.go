package chat_test

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"pgregory.net/rapid"

	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

func tooLong() string { return strings.Repeat("é", chat.MaxContentChars+1) }

func TestSendAddsAMessageAndMarksTheWorkspaceActive(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "first")

	if _, err := f.pool.Exec(
		t.Context(),
		`UPDATE project_workspaces SET updated_at = now() - interval '1 day' WHERE id = $1`,
		w.ID,
	); err != nil {
		t.Fatal(err)
	}

	m, err := f.chats.Send(t.Context(), u, w.ChatID, strings.Repeat("é", chat.MaxContentChars), "")
	if err != nil {
		t.Fatal(err)
	}

	if m.Role != chat.RoleUser || m.Type != chat.TypeResult || m.ID == uuid.Nil {
		t.Fatalf("Send = %+v, want a user result Message", m)
	}

	if got, err := f.projects.Get(t.Context(), u.ID, w.ID); err != nil || time.Since(got.UpdatedAt) > time.Minute {
		t.Fatalf("Workspace %+v (%v), want it marked active", got, err)
	}

	if n := f.remaining(t, u); n != 8 {
		t.Fatalf("%d Credits left, want 8", n)
	}
}

func TestSendRejectsInvalidContentWithoutSpending(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "first")

	for _, tt := range []struct {
		content string
		want    error
	}{{"", chat.ErrEmptyMessage}, {"\t ", chat.ErrEmptyMessage}, {tooLong(), chat.ErrMessageTooLong}} {
		if _, err := f.chats.Send(t.Context(), u, w.ChatID, tt.content, ""); !errors.Is(err, tt.want) {
			t.Errorf("Send(%.20q): %v, want %v", tt.content, err, tt.want)
		}
	}

	if n := f.remaining(t, u); n != 9 {
		t.Fatalf("%d Credits left, want 9", n)
	}
}

func TestMessagesIncludeLinkedAttachmentMetadata(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "look at this")
	first := f.messageIDs(t, u, w.ChatID)[0]
	attachment := f.attach(t, u, first)

	messages, err := f.chats.Messages(t.Context(), u, w.ChatID)
	if err != nil {
		t.Fatal(err)
	}

	want := []chat.Attachment{{ID: attachment, MimeType: "image/png", Width: 64, Height: 32}}
	if !slices.Equal(messages[0].Attachments, want) {
		t.Fatalf("Attachments %+v, want %+v", messages[0].Attachments, want)
	}
}

func TestEditReplacesAUserMessageAndDeletesEverythingAfterIt(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "first question")
	f.answer(t, w.ChatID, chat.TypeResult, "first answer")
	second := f.send(t, u, w.ChatID, "second question")
	f.answer(t, w.ChatID, chat.TypeResult, "second answer")

	prompt, err := f.chats.Edit(t.Context(), u, w.ChatID, second, "  better question  ", "")
	if err != nil {
		t.Fatal(err)
	}

	if prompt != (chat.Prompt{Content: "better question"}) {
		t.Fatalf("Edit = %+v, want the trimmed content", prompt)
	}

	want := []string{"user: first question", "assistant: first answer", "user: better question"}
	if got := f.history(t, u, w.ChatID); !slices.Equal(got, want) {
		t.Fatalf("history %q, want %q", got, want)
	}

	if n := f.remaining(t, u); n != 7 {
		t.Fatalf("%d Credits left, want 7", n)
	}
}

func TestEditRejectsAnythingButTheUsersOwnMessageInThisChat(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "question")
	answer := f.answer(t, w.ChatID, chat.TypeResult, "answer")
	elsewhere := f.messageIDs(t, u, f.start(t, u, "another Chat").ChatID)[0]
	before := f.history(t, u, w.ChatID)

	for name, id := range map[string]uuid.UUID{"answer": answer, "other Chat's Message": elsewhere, "missing": uuid.New()} {
		if _, err := f.chats.Edit(t.Context(), u, w.ChatID, id, "new text", ""); !errors.Is(err, chat.ErrNotEditable) {
			t.Errorf("Edit of %s: %v, want ErrNotEditable", name, err)
		}
	}

	if got := f.history(t, u, w.ChatID); !slices.Equal(got, before) {
		t.Fatalf("history %q, want %q unchanged", got, before)
	}

	if n := f.remaining(t, u); n != 8 {
		t.Fatalf("%d Credits left, want 8: rejected edits are free", n)
	}
}

func TestEditAllowsRemovingTheTextOnlyFromAnImageMessage(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "caption")
	first := f.messageIDs(t, u, w.ChatID)[0]
	textOnly := f.send(t, u, w.ChatID, "text only")

	if _, err := f.chats.Edit(t.Context(), u, w.ChatID, textOnly, "  ", ""); !errors.Is(err, chat.ErrEmptyMessage) {
		t.Fatalf("emptying a text Message: %v, want ErrEmptyMessage", err)
	}

	f.attach(t, u, first)

	prompt, err := f.chats.Edit(t.Context(), u, w.ChatID, first, "  ", "")
	if err != nil || prompt != (chat.Prompt{Content: "", HasAttachments: true}) {
		t.Fatalf("emptying an image Message: %+v, %v", prompt, err)
	}
}

func TestRetryOfAUserMessageKeepsItAndDeletesWhatFollows(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "question")
	first := f.messageIDs(t, u, w.ChatID)[0]
	f.answer(t, w.ChatID, chat.TypeError, "provider failed")

	prompt, err := f.chats.Retry(t.Context(), u, w.ChatID, first, "")
	if err != nil || prompt != (chat.Prompt{Content: "question"}) {
		t.Fatalf("Retry = %+v, %v; want the question", prompt, err)
	}

	if got := f.history(t, u, w.ChatID); !slices.Equal(got, []string{"user: question"}) {
		t.Fatalf("history %q, want only the question", got)
	}
}

func TestRetryOfAnAnswerDeletesItAndAnswersThePromptBeforeIt(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "first")
	first := f.messageIDs(t, u, w.ChatID)[0]
	f.attach(t, u, first)
	answer := f.answer(t, w.ChatID, chat.TypeResult, "answer")
	f.send(t, u, w.ChatID, "follow-up")

	prompt, err := f.chats.Retry(t.Context(), u, w.ChatID, answer, "")
	if err != nil || prompt != (chat.Prompt{Content: "first", HasAttachments: true}) {
		t.Fatalf("Retry = %+v, %v; want the first prompt with its image", prompt, err)
	}

	if got := f.history(t, u, w.ChatID); !slices.Equal(got, []string{"user: first"}) {
		t.Fatalf("history %q, want only the first prompt", got)
	}
}

func TestRetryRejectsWhatCannotBeRetriedWithoutSpending(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "question")
	summary := f.answer(t, w.ChatID, chat.TypeSummary, "summary")

	orphan := f.start(t, u, "x")
	first := f.messageIDs(t, u, orphan.ChatID)[0]

	if _, err := f.pool.Exec(t.Context(), `DELETE FROM messages WHERE id = $1`, first); err != nil {
		t.Fatal(err)
	}

	unanswerable := f.answer(t, orphan.ChatID, chat.TypeResult, "answer with no prompt")
	spent := f.remaining(t, u)

	for name, tt := range map[string]struct {
		chatID, messageID uuid.UUID
		want              error
	}{
		"summary":               {w.ChatID, summary, chat.ErrSummaryRetry},
		"answer with no prompt": {orphan.ChatID, unanswerable, chat.ErrNothingToRetry},
		"missing Message":       {w.ChatID, uuid.New(), chat.ErrMessageNotFound},
		"other Chat's Message":  {w.ChatID, unanswerable, chat.ErrMessageNotFound},
	} {
		if _, err := f.chats.Retry(t.Context(), u, tt.chatID, tt.messageID, ""); !errors.Is(err, tt.want) {
			t.Errorf("Retry of %s: %v, want %v", name, err, tt.want)
		}
	}

	if n := f.remaining(t, u); n != spent {
		t.Fatalf("%d Credits left, want %d: rejected retries are free", n, spent)
	}
}

func TestEditAndRetryChangeNothingWithoutACredit(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "question")
	first := f.messageIDs(t, u, w.ChatID)[0]
	f.answer(t, w.ChatID, chat.TypeResult, "answer")
	before := f.history(t, u, w.ChatID)
	f.spendAll(t, u)

	if _, err := f.chats.Edit(
		t.Context(),
		u,
		w.ChatID,
		first,
		"changed",
		"",
	); !errors.Is(
		err,
		usage.ErrCreditsExhausted,
	) {
		t.Errorf("Edit: %v, want ErrCreditsExhausted", err)
	}

	if _, err := f.chats.Retry(t.Context(), u, w.ChatID, first, ""); !errors.Is(err, usage.ErrCreditsExhausted) {
		t.Errorf("Retry: %v, want ErrCreditsExhausted", err)
	}

	if got := f.history(t, u, w.ChatID); !slices.Equal(got, before) {
		t.Fatalf("history %q, want %q unchanged", got, before)
	}
}

func TestHistoryFollowsEveryEditAndRetry(t *testing.T) {
	f := newFixture(t)

	rapid.Check(t, func(rt *rapid.T) {
		u := f.user(t)
		w := f.start(t, u, "q0")

		type entry struct {
			id   uuid.UUID
			line string
		}

		model := []entry{{f.messageIDs(t, u, w.ChatID)[0], "user: q0"}}
		pick := func(rt *rapid.T, label string) int { return rapid.IntRange(0, len(model)-1).Draw(rt, label) }

		u.Plan = user.PlanPro
		charged := 1

		refill := func() {
			if charged++; charged < usage.Allowance(user.PlanPro) {
				return
			}

			if _, err := f.pool.Exec(
				t.Context(),
				`UPDATE credit_usage SET credits_used = 0 WHERE user_id = $1`,
				u.ID,
			); err != nil {
				rt.Fatal(err)
			}

			charged = 1
		}

		rt.Repeat(map[string]func(*rapid.T){
			"send": func(rt *rapid.T) {
				refill()

				content := rapid.StringMatching(`[a-z]{1,8}`).Draw(rt, "content")
				model = append(model, entry{f.send(t, u, w.ChatID, content), "user: " + content})
			},
			"answer": func(rt *rapid.T) {
				content := rapid.StringMatching(`[a-z]{1,8}`).Draw(rt, "content")
				model = append(model, entry{f.answer(t, w.ChatID, chat.TypeResult, content), "assistant: " + content})
			},
			"edit": func(rt *rapid.T) {
				refill()

				i := pick(rt, "message")
				content := rapid.StringMatching(`[a-z]{1,8}`).Draw(rt, "content")

				_, err := f.chats.Edit(t.Context(), u, w.ChatID, model[i].id, content, "")
				if strings.HasPrefix(model[i].line, "assistant: ") {
					if !errors.Is(err, chat.ErrNotEditable) {
						rt.Fatalf("edit of an answer: %v, want ErrNotEditable", err)
					}

					return
				}

				if err != nil {
					rt.Fatal(err)
				}

				model = append(model[:i], entry{model[i].id, "user: " + content})
			},
			"retry": func(rt *rapid.T) {
				refill()

				i := pick(rt, "message")
				isAnswer := strings.HasPrefix(model[i].line, "assistant: ")
				hasPrompt := slices.ContainsFunc(
					model[:i],
					func(e entry) bool { return strings.HasPrefix(e.line, "user: ") },
				)

				_, err := f.chats.Retry(t.Context(), u, w.ChatID, model[i].id, "")

				switch {
				case isAnswer && !hasPrompt:
					if !errors.Is(err, chat.ErrNothingToRetry) {
						rt.Fatalf("retry of an unprompted answer: %v, want ErrNothingToRetry", err)
					}
				case err != nil:
					rt.Fatal(err)
				case isAnswer:
					model = model[:i]
				default:
					model = model[:i+1]
				}
			},
		})

		want := make([]string, len(model))
		for i, e := range model {
			want[i] = e.line
		}

		if got := f.history(t, u, w.ChatID); !slices.Equal(got, want) {
			rt.Fatalf("history %q, want %q", got, want)
		}
	})
}

func (f fixture) send(t *testing.T, u user.User, chatID uuid.UUID, content string) uuid.UUID {
	t.Helper()

	return f.sendKeyed(t, u, chatID, content, "")
}

func (f fixture) sendKeyed(t *testing.T, u user.User, chatID uuid.UUID, content, key string) uuid.UUID {
	t.Helper()

	m, err := f.chats.Send(t.Context(), u, chatID, content, key)
	if err != nil {
		t.Fatal(err)
	}

	return m.ID
}

func (f fixture) messageIDs(t *testing.T, u user.User, chatID uuid.UUID) []uuid.UUID {
	t.Helper()

	messages, err := f.chats.Messages(t.Context(), u, chatID)
	if err != nil {
		t.Fatal(err)
	}

	ids := make([]uuid.UUID, len(messages))
	for i, m := range messages {
		ids[i] = m.ID
	}

	return ids
}

func (f fixture) attach(t *testing.T, u user.User, messageID uuid.UUID) uuid.UUID {
	t.Helper()

	var id uuid.UUID
	if err := f.pool.QueryRow(t.Context(), `INSERT INTO attachments
		(user_id, message_id, status, object_key, mime_type, byte_size, width, height)
		VALUES ($1, $2, 'ready', $3, 'image/png', 1024, 64, 32) RETURNING id`,
		u.ID, messageID, "u/"+uuid.NewString()).Scan(&id); err != nil {
		t.Fatal(err)
	}

	return id
}

func TestHistoryOrderFollowsPositionsEvenWhenTimestampsTie(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "m0")

	want := []string{"user: m0"}

	for i := 1; i <= 20; i++ {
		content := fmt.Sprintf("m%d", i)
		if _, err := f.pool.Exec(t.Context(), `INSERT INTO messages (chat_id, position, role, type, content, created_at)
			SELECT $1, max(position) + 1, 'assistant', 'result', $2, '2030-01-01T00:00:00Z' FROM messages WHERE chat_id = $1`,
			w.ChatID, content); err != nil {
			t.Fatal(err)
		}

		want = append(want, "assistant: "+content)
	}

	if got := f.history(t, u, w.ChatID); !slices.Equal(got, want) {
		t.Fatalf("history %q, want insertion order %q", got, want)
	}

	if _, err := f.chats.Retry(t.Context(), u, w.ChatID, f.messageIDs(t, u, w.ChatID)[0], ""); err != nil {
		t.Fatal(err)
	}

	if got := f.history(t, u, w.ChatID); !slices.Equal(got, want[:1]) {
		t.Fatalf("history after retry %q, want %q", got, want[:1])
	}
}

func TestAMessageIsOrderedByWhenItsChangeTookTheLockNotWhenItsTransactionBegan(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "first")

	early, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = early.Rollback(t.Context()) }()

	if _, err := early.Exec(t.Context(), `SELECT now()`); err != nil {
		t.Fatal(err)
	}

	f.send(t, u, w.ChatID, "later transaction")

	if _, err := early.Exec(t.Context(), `SELECT 1 FROM chats WHERE id = $1 FOR UPDATE`, w.ChatID); err != nil {
		t.Fatal(err)
	}

	if _, err := early.Exec(t.Context(), `INSERT INTO messages (chat_id, position, role, type, content)
		SELECT $1, max(position) + 1, 'assistant', 'result', 'earlier transaction' FROM messages WHERE chat_id = $1`,
		w.ChatID); err != nil {
		t.Fatal(err)
	}

	if err := early.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	want := []string{"user: first", "user: later transaction", "assistant: earlier transaction"}
	if got := f.history(t, u, w.ChatID); !slices.Equal(got, want) {
		t.Fatalf("history %q, want %q", got, want)
	}
}

func TestTruncationDeletesOnlyTheAttachmentsOfDeletedMessages(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "first")
	first := f.messageIDs(t, u, w.ChatID)[0]
	kept := f.attach(t, u, first)
	f.answer(t, w.ChatID, chat.TypeResult, "answer")
	second := f.send(t, u, w.ChatID, "second")
	f.attach(t, u, second)

	if _, err := f.chats.Edit(t.Context(), u, w.ChatID, first, "first, edited", ""); err != nil {
		t.Fatal(err)
	}

	rows, err := f.pool.Query(t.Context(), `SELECT a.id FROM attachments a WHERE a.user_id = $1`, u.ID)
	if err != nil {
		t.Fatal(err)
	}

	left, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(left, []uuid.UUID{kept}) {
		t.Fatalf("Attachments %v remain, want only the edited Message's %s", left, kept)
	}

	messages, err := f.chats.Messages(t.Context(), u, w.ChatID)
	if err != nil || len(messages) != 1 || len(messages[0].Attachments) != 1 {
		t.Fatalf("history %+v (%v), want the edited Message with its image", messages, err)
	}
}

func (f fixture) generation(t *testing.T, chatID uuid.UUID) uuid.UUID {
	t.Helper()

	var id uuid.NullUUID
	if err := f.pool.QueryRow(t.Context(), `SELECT pending_generation_id FROM chats WHERE id = $1`, chatID).
		Scan(&id); err != nil {
		t.Fatal(err)
	}

	if !id.Valid {
		t.Fatalf("Chat %s waits for no generation", chatID)
	}

	return id.UUID
}

func TestEveryCreditSpentStartsANewGeneration(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "question")
	first := f.messageIDs(t, u, w.ChatID)[0]
	seen := map[uuid.UUID]bool{f.generation(t, w.ChatID): true}

	for name, change := range map[string]func() error{
		"send": func() error { _, err := f.chats.Send(t.Context(), u, w.ChatID, "more", ""); return err },
		"edit": func() error { _, err := f.chats.Edit(t.Context(), u, w.ChatID, first, "better", ""); return err },
		"retry": func() error {
			_, err := f.chats.Retry(t.Context(), u, w.ChatID, first, "")
			return err
		},
	} {
		if err := change(); err != nil {
			t.Fatal(err)
		}

		g := f.generation(t, w.ChatID)
		if seen[g] {
			t.Fatalf("%s kept generation %s; an older inference attempt could still store its answer", name, g)
		}

		seen[g] = true
	}
}

func TestARetryOfAnUnchangedPromptSupersedesTheRunningGeneration(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "question")
	prompt := f.messageIDs(t, u, w.ChatID)[0]

	running := f.generation(t, w.ChatID)

	before, err := f.chats.Messages(t.Context(), u, w.ChatID)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.chats.Retry(t.Context(), u, w.ChatID, prompt, ""); err != nil {
		t.Fatal(err)
	}

	after, err := f.chats.Messages(t.Context(), u, w.ChatID)
	if err != nil {
		t.Fatal(err)
	}

	if len(after) != 1 || after[0].ID != before[0].ID || !after[0].UpdatedAt.Equal(before[0].UpdatedAt) {
		t.Fatalf("history %+v, want the unchanged prompt %+v", after, before[0])
	}

	if f.generation(t, w.ChatID) == running {
		t.Fatal("the retry left the running attempt's generation current")
	}
}

func TestRejectedChangesAndReplaysKeepTheGeneration(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "question")
	f.sendKeyed(t, u, w.ChatID, "more", "key")
	current := f.generation(t, w.ChatID)

	if _, err := f.chats.Send(t.Context(), u, w.ChatID, " ", ""); !errors.Is(err, chat.ErrEmptyMessage) {
		t.Fatal(err)
	}

	f.sendKeyed(t, u, w.ChatID, "more", "key")
	f.spendAll(t, u)

	if _, err := f.chats.Send(t.Context(), u, w.ChatID, "more", ""); !errors.Is(err, usage.ErrCreditsExhausted) {
		t.Fatal(err)
	}

	if g := f.generation(t, w.ChatID); g != current {
		t.Fatalf("generation moved from %s to %s without a Credit spent", current, g)
	}
}

func (f fixture) readHistory(t *testing.T, u user.User, chatID uuid.UUID) <-chan []chat.Message {
	t.Helper()

	read := make(chan []chat.Message, 1)

	go func() {
		messages, err := f.chats.Messages(t.Context(), u, chatID)
		if err != nil && !errors.Is(err, chat.ErrNotFound) {
			t.Error(err)
		}

		read <- messages
	}()

	return read
}

func (f fixture) lockTable(t *testing.T, table string) pgx.Tx {
	t.Helper()

	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = tx.Rollback(t.Context()) })

	if _, err := tx.Exec(t.Context(), `LOCK TABLE `+table+` IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}

	return tx
}

func TestHistoryReadDuringAnEditIsOneSnapshot(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "first")
	f.answer(t, w.ChatID, chat.TypeResult, "answer")
	f.attach(t, u, f.send(t, u, w.ChatID, "with an image"))

	editor := f.lockTable(t, "attachments")
	read := f.readHistory(t, u, w.ChatID)

	databasetest.WaitUntilBlockedBy(t, f.pool, editor)

	if _, err := editor.Exec(
		t.Context(),
		`DELETE FROM messages WHERE chat_id = $1 AND position > 1`,
		w.ChatID,
	); err != nil {
		t.Fatal(err)
	}

	if err := editor.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	switch got := <-read; {
	case len(got) == 1:
	case len(got) == 3 && len(got[2].Attachments) == 1:
	default:
		t.Fatalf("read %d Messages, the last with %d Attachments; want 1 Message, or 3 with the image",
			len(got), len(got[len(got)-1].Attachments))
	}
}

func TestHistoryReadDuringADeleteIsNeverEmpty(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "first")

	deleter := f.lockTable(t, "messages")
	read := f.readHistory(t, u, w.ChatID)

	databasetest.WaitUntilBlockedBy(t, f.pool, deleter)

	if _, err := deleter.Exec(t.Context(), `DELETE FROM project_workspaces WHERE id = $1`, w.ID); err != nil {
		t.Fatal(err)
	}

	if err := deleter.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	if got := <-read; got != nil && len(got) == 0 {
		t.Fatal("read an empty history for a Chat that always had a Message")
	}
}

func TestContentWithANulCharacterIsRejectedWithoutSpending(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)

	if _, err := f.chats.Start(t.Context(), u, "a\x00b", ""); !errors.Is(err, chat.ErrInvalidText) {
		t.Fatalf("Start: %v, want ErrInvalidText", err)
	}

	w := f.start(t, u, "first")
	if _, err := f.chats.Send(t.Context(), u, w.ChatID, "a\x00b", ""); !errors.Is(err, chat.ErrInvalidText) {
		t.Fatalf("Send: %v, want ErrInvalidText", err)
	}

	if n := f.remaining(t, u); n != 9 {
		t.Fatalf("%d Credits left, want 9", n)
	}
}

func TestOnlyCommitChangeSpendsCreditsAndWritesHistory(t *testing.T) {
	t.Parallel()

	allowed := map[string][]string{
		"ChargeTx":             {"Service.commitChange"},
		"StartGeneration":      {"Service.commitChange"},
		"AppendMessage":        {"appendPrompt.apply", "Completion.save"},
		"UpdateMessageContent": {"editPrompt.apply"},
		"TruncateMessages":     {"editPrompt.apply", "answerAgain.apply"},
		"HoldTx": {
			"Service.changeHistory",
			"Service.BeginAgentGenerationTx",
			"Service.LockAgentPublicationTx",
		},
		"TouchTx": {"Service.changeHistory"},
	}

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}

	fset := token.NewFileSet()

	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}

		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}

		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}

			owner := fn.Name.Name
			if fn.Recv != nil {
				recv := fn.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}

				if ident, ok := recv.(*ast.Ident); ok {
					owner = ident.Name + "." + owner
				}
			}

			ast.Inspect(fn, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}

				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}

				if owners, ok := allowed[sel.Sel.Name]; ok && !slices.Contains(owners, owner) {
					t.Errorf("%s: %s calls %s; only %v may", fset.Position(call.Pos()), owner, sel.Sel.Name, owners)
				}

				return true
			})
		}
	}
}
