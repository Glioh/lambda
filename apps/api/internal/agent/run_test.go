package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

type directory struct{}

func (directory) LinkExternalID(context.Context, string, uuid.UUID) error { return nil }

type fixture struct {
	pool     *pgxpool.Pool
	users    *user.Service
	projects *project.Service
	chats    *chat.Service
	runs     *agent.Service
	credits  *usage.Service
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	p := databasetest.New(t)
	users := user.NewService(p, directory{}, slog.New(slog.DiscardHandler))
	projects, credits := project.NewService(p), usage.NewService(p)
	chats := chat.NewService(p, projects, credits)

	return fixture{
		pool:     p,
		users:    users,
		projects: projects,
		chats:    chats,
		credits:  credits,
		runs:     agent.NewService(p, chats),
	}
}

func (f fixture) newUser(t *testing.T) user.User {
	t.Helper()

	u, err := f.users.Provision(t.Context(), "agent_"+uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}

	return u
}

func (f fixture) newChat(t *testing.T, u user.User) project.Workspace {
	t.Helper()

	w, err := f.chats.Start(t.Context(), u, "prompt", "")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.pool.Exec(
		t.Context(),
		`UPDATE chats SET pending_generation_id = NULL WHERE id = $1`,
		w.ChatID,
	); err != nil {
		t.Fatal(err)
	}

	return w
}

func (f fixture) remaining(t *testing.T, u user.User) int {
	t.Helper()

	status, err := f.credits.Status(t.Context(), u)
	if err != nil {
		t.Fatal(err)
	}

	return status.Remaining
}

func TestStartReplayOwnershipAndCreditIsolation(t *testing.T) {
	f := newFixture(t)
	u, other := f.newUser(t), f.newUser(t)
	w := f.newChat(t, u)
	otherChat := f.newChat(t, u)

	remaining := f.remaining(t, u)
	first, replay, err := f.runs.Start(t.Context(), u, w.ChatID, "start-key", "mock-v1", []byte(`{"task":"one"}`))
	if err != nil || replay {
		t.Fatalf("start: replay=%v err=%v", replay, err)
	}

	second, replay, err := f.runs.Start(t.Context(), u, w.ChatID, "start-key", "mock-v1", []byte(`{"task":"one"}`))
	if err != nil || !replay || second.ID != first.ID || second.GenerationID != first.GenerationID {
		t.Fatalf("replay=%v run=%+v err=%v", replay, second, err)
	}

	if _, _, err := f.runs.Start(
		t.Context(),
		u,
		w.ChatID,
		"start-key",
		"mock-v1",
		[]byte(`{"task":"two"}`),
	); !errors.Is(
		err,
		agent.ErrIdempotencyMismatch,
	) {
		t.Fatalf("mismatch: %v", err)
	}

	if _, _, err := f.runs.Start(
		t.Context(),
		u,
		w.ChatID,
		"start-key",
		"mock-v2",
		[]byte(`{"task":"one"}`),
	); !errors.Is(
		err,
		agent.ErrIdempotencyMismatch,
	) {
		t.Fatalf("config version mismatch: %v", err)
	}

	if _, _, err := f.runs.Start(
		t.Context(),
		u,
		otherChat.ChatID,
		"start-key",
		"mock-v1",
		[]byte(`{"task":"one"}`),
	); !errors.Is(
		err,
		agent.ErrIdempotencyMismatch,
	) {
		t.Fatalf("mismatched Chat: %v", err)
	}

	if _, _, err := f.runs.Start(
		t.Context(),
		other,
		w.ChatID,
		"other-key",
		"mock-v1",
		nil,
	); !errors.Is(
		err,
		chat.ErrNotFound,
	) {
		t.Fatalf("cross-User Chat: %v", err)
	}

	if got := f.remaining(t, u); got != remaining {
		t.Fatalf("Credits changed: %d -> %d", remaining, got)
	}

	messages, err := f.chats.Messages(t.Context(), u, w.ChatID)
	if err != nil || len(messages) != 1 {
		t.Fatalf("messages=%d err=%v", len(messages), err)
	}
}

func TestDiscoverToolsRequiresOwnedCurrentRunningRun(t *testing.T) {
	f := newFixture(t)
	u, other := f.newUser(t), f.newUser(t)
	w := f.newChat(t, u)

	run, _, err := f.runs.Start(t.Context(), u, w.ChatID, "discover", "mock-v1", nil)
	if err != nil {
		t.Fatal(err)
	}

	page, err := f.runs.DiscoverTools(t.Context(), u, run.ID, "", 10)
	if err != nil || len(page.Tools) != 1 || page.Tools[0].Name != "mock.v1.read" || page.NextCursor != "" {
		t.Fatalf("discovery=%+v err=%v", page, err)
	}

	if page.Tools[0].Backend != "native_mock" || page.Tools[0].Effect != "read" ||
		page.Tools[0].SchemaDigest == "" || len(page.Tools[0].InputSchema) == 0 {
		t.Fatalf("incomplete descriptor: %+v", page.Tools[0])
	}

	page.Tools[0].InputSchema[0] = 'x'
	next, err := f.runs.DiscoverTools(t.Context(), u, run.ID, "", 10)
	if err != nil || !json.Valid(next.Tools[0].InputSchema) {
		t.Fatalf("discovery metadata mutation leaked: page=%+v err=%v", next, err)
	}

	if _, err := f.runs.DiscoverTools(t.Context(), other, run.ID, "", 10); !errors.Is(err, agent.ErrRunNotFound) {
		t.Fatalf("cross-User discovery: %v", err)
	}

	if _, err := f.runs.DiscoverTools(
		t.Context(),
		u,
		run.ID,
		"tampered",
		10,
	); !errors.Is(
		err,
		agent.ErrInvalidRequest,
	) {
		t.Fatalf("tampered cursor: %v", err)
	}

	if _, err := f.runs.DiscoverTools(t.Context(), u, run.ID, "", 11); !errors.Is(err, agent.ErrInvalidRequest) {
		t.Fatalf("oversized page: %v", err)
	}

	stale, _, err := f.runs.Start(t.Context(), u, w.ChatID, "discover-next", "mock-v1", nil)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.runs.DiscoverTools(t.Context(), u, run.ID, "", 10); !errors.Is(err, agent.ErrRunTerminal) {
		t.Fatalf("superseded discovery: %v", err)
	}

	if _, err := f.runs.DiscoverTools(t.Context(), u, stale.ID, "", 10); err != nil {
		t.Fatalf("current run discovery: %v", err)
	}

	if _, err := f.runs.Cancel(t.Context(), u, stale.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := f.runs.DiscoverTools(t.Context(), u, stale.ID, "", 10); !errors.Is(err, agent.ErrRunTerminal) {
		t.Fatalf("terminal discovery: %v", err)
	}

	deletedWorkspace := f.newChat(t, u)

	deleted, _, err := f.runs.Start(t.Context(), u, deletedWorkspace.ChatID, "discover-delete", "mock-v1", nil)
	if err != nil {
		t.Fatal(err)
	}

	if err := f.projects.Delete(t.Context(), u.ID, deletedWorkspace.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := f.runs.DiscoverTools(t.Context(), u, deleted.ID, "", 10); !errors.Is(err, agent.ErrRunNotFound) {
		t.Fatalf("deleted run discovery: %v", err)
	}
}

func TestStartDoesNotClaimAnOrdinaryPendingGeneration(t *testing.T) {
	f := newFixture(t)

	u := f.newUser(t)
	w := f.newChat(t, u)
	if _, err := f.pool.Exec(
		t.Context(),
		`UPDATE chats SET pending_generation_id = $2 WHERE id = $1`,
		w.ChatID,
		uuid.New(),
	); err != nil {
		t.Fatal(err)
	}

	remaining := f.remaining(t, u)
	if _, _, err := f.runs.Start(
		t.Context(),
		u,
		w.ChatID,
		"pending",
		"mock-v1",
		nil,
	); !errors.Is(
		err,
		chat.ErrGenerationInProgress,
	) {
		t.Fatalf("start with ordinary generation pending: %v", err)
	}

	if got := f.remaining(t, u); got != remaining {
		t.Fatalf("Credits changed: %d -> %d", remaining, got)
	}

	var runs int
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_runs`).Scan(&runs); err != nil || runs != 0 {
		t.Fatalf("runs=%d err=%v", runs, err)
	}
}

func TestConcurrentStartDedupeAndInvocationReplay(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)

	type response struct {
		run    agent.Run
		replay bool
		err    error
	}

	results := make(chan response, 2)

	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			run, replay, err := f.runs.Start(t.Context(), u, w.ChatID, "racing-key", "mock-v1", nil)
			results <- response{run, replay, err}
		})
	}

	wg.Wait()
	close(results)

	var run agent.Run

	count, replays := 0, 0

	for got := range results {
		if got.err != nil {
			t.Fatal(got.err)
		}

		if run.ID != uuid.Nil && got.run.ID != run.ID {
			t.Fatalf("different runs: %s and %s", run.ID, got.run.ID)
		}

		run = got.run
		count++

		if got.replay {
			replays++
		}
	}

	if count != 2 || replays != 1 {
		t.Fatalf("starts=%d replays=%d", count, replays)
	}

	firstChat, secondChat := f.newChat(t, u), f.newChat(t, u)
	conflicts := make(chan error, 2)

	var conflictWG sync.WaitGroup
	conflictWG.Go(func() {
		_, _, err := f.runs.Start(t.Context(), u, firstChat.ChatID, "racing-fingerprint", "mock-v1", []byte("first"))
		conflicts <- err
	})
	conflictWG.Go(func() {
		_, _, err := f.runs.Start(t.Context(), u, secondChat.ChatID, "racing-fingerprint", "mock-v1", []byte("second"))
		conflicts <- err
	})
	conflictWG.Wait()
	close(conflicts)

	created, mismatched := 0, 0

	for err := range conflicts {
		switch {
		case err == nil:
			created++
		case errors.Is(err, agent.ErrIdempotencyMismatch):
			mismatched++
		default:
			t.Fatal(err)
		}
	}

	if created != 1 || mismatched != 1 {
		t.Fatalf("different fingerprint: created=%d mismatched=%d", created, mismatched)
	}

	invocationID, attemptID := uuid.New(), uuid.New()

	request := ai.InvocationRequest{
		InvocationID: invocationID.String(),
		AttemptID:    attemptID.String(),
		Messages:     []ai.InvocationMessage{{Role: ai.RoleUser, Content: "prompt"}},
	}
	result := ai.InvocationResult{
		InvocationID: request.InvocationID, AttemptID: request.AttemptID,
		Content: []ai.ContentBlock{{Text: "answer"}}, Stop: ai.StopFinal,
		Usage: ai.Usage{Certainty: ai.UsageFinal, Input: 3, Output: 2},
	}
	if replay, err := f.runs.RecordAttempt(
		t.Context(),
		u,
		run.ID,
		invocationID,
		attemptID,
		1,
		request,
		result,
		nil,
	); err != nil ||
		replay {
		t.Fatalf("record: replay=%v err=%v", replay, err)
	}

	if replay, err := f.runs.RecordAttempt(
		t.Context(),
		u,
		run.ID,
		invocationID,
		attemptID,
		1,
		request,
		result,
		nil,
	); err != nil ||
		!replay {
		t.Fatalf("attempt replay: replay=%v err=%v", replay, err)
	}

	var attempts, steps int
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_attempts WHERE run_id = $1`, run.ID).
		Scan(&attempts); err != nil {
		t.Fatal(err)
	}

	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_steps WHERE run_id = $1`, run.ID).
		Scan(&steps); err != nil {
		t.Fatal(err)
	}

	if attempts != 1 || steps != 1 {
		t.Fatalf("attempts=%d steps=%d", attempts, steps)
	}

	changed := result
	changed.Content = []ai.ContentBlock{{Text: "different"}}
	if _, err := f.runs.RecordAttempt(
		t.Context(),
		u,
		run.ID,
		invocationID,
		attemptID,
		1,
		request,
		changed,
		nil,
	); !errors.Is(
		err,
		agent.ErrIdentityMismatch,
	) {
		t.Fatalf("attempt mismatch: %v", err)
	}

	changedRequest := request
	changedRequest.Messages = []ai.InvocationMessage{{Role: ai.RoleUser, Content: "other prompt"}}
	if _, err := f.runs.RecordAttempt(
		t.Context(),
		u,
		run.ID,
		invocationID,
		attemptID,
		1,
		changedRequest,
		result,
		nil,
	); !errors.Is(
		err,
		agent.ErrIdentityMismatch,
	) {
		t.Fatalf("request mismatch: %v", err)
	}
}

func TestWorkspaceDeletionWinsAgainstBlockedFinalization(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)

	run, _, err := f.runs.Start(t.Context(), u, w.ChatID, "delete-race", "mock-v1", nil)
	if err != nil {
		t.Fatal(err)
	}

	holder, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = holder.Rollback(t.Context()) }()

	if _, err := holder.Exec(
		t.Context(),
		`SELECT id FROM project_workspaces WHERE id = $1 FOR UPDATE`,
		w.ID,
	); err != nil {
		t.Fatal(err)
	}

	finalized := make(chan error, 1)

	go func() { _, err := f.runs.Finalize(t.Context(), u, run.ID, "succeeded", "late"); finalized <- err }()

	databasetest.WaitUntilBlockedBy(t, f.pool, holder)

	if _, err := holder.Exec(t.Context(), `DELETE FROM project_workspaces WHERE id = $1`, w.ID); err != nil {
		t.Fatal(err)
	}

	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := <-finalized; !errors.Is(err, chat.ErrNotFound) {
		t.Fatalf("finalize after delete: %v", err)
	}

	var count int
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_runs WHERE id = $1`, run.ID).
		Scan(&count); err != nil ||
		count != 0 {
		t.Fatalf("deleted run count=%d err=%v", count, err)
	}
}

func TestFinalizeSupersessionReplayDeletionAndCancelRace(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)
	remaining := f.remaining(t, u)

	old, _, err := f.runs.Start(t.Context(), u, w.ChatID, "old", "mock-v1", nil)
	if err != nil {
		t.Fatal(err)
	}

	current, _, err := f.runs.Start(t.Context(), u, w.ChatID, "new", "mock-v1", nil)
	if err != nil {
		t.Fatal(err)
	}

	stale, err := f.runs.Finalize(t.Context(), u, old.ID, "succeeded", "stale")
	if err != nil || stale.Status != "superseded" {
		t.Fatalf("stale=%+v err=%v", stale, err)
	}

	first, err := f.runs.Finalize(t.Context(), u, current.ID, "succeeded", "answer")
	if err != nil {
		t.Fatal(err)
	}

	// A normal terminal replay returns this result; the lost-ack fault is tested separately.
	second, err := f.runs.Finalize(t.Context(), u, current.ID, "failed", "different")
	if err != nil || second.Status != "succeeded" || second.PublicationID != first.PublicationID {
		t.Fatalf("reconcile=%+v err=%v", second, err)
	}

	messages, err := f.chats.Messages(t.Context(), u, w.ChatID)
	if err != nil || len(messages) != 2 || messages[1].Content != "answer" {
		t.Fatalf("messages=%+v err=%v", messages, err)
	}

	if got := f.remaining(t, u); got != remaining {
		t.Fatalf("agent changed Credits: %d -> %d", remaining, got)
	}

	cancelRun, _, err := f.runs.Start(t.Context(), u, w.ChatID, "cancel-race", "mock-v1", nil)
	if err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})

	var wg sync.WaitGroup

	errs := make(chan error, 2)

	wg.Go(func() {
		<-start

		_, err := f.runs.Finalize(t.Context(), u, cancelRun.ID, "succeeded", "race answer")
		errs <- err
	})
	wg.Go(func() { <-start; _, err := f.runs.Cancel(t.Context(), u, cancelRun.ID); errs <- err })

	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	messages, err = f.chats.Messages(t.Context(), u, w.ChatID)
	if err != nil {
		t.Fatal(err)
	}

	answers := 0

	for _, message := range messages {
		if message.Content == "race answer" {
			answers++
		}
	}

	if answers > 1 {
		t.Fatalf("published raced answer %d times", answers)
	}

	final, err := f.runs.Get(t.Context(), u, cancelRun.ID)
	if err != nil || final.Status != "succeeded" && final.Status != "cancelled" {
		t.Fatalf("terminal=%+v err=%v", final, err)
	}

	deleted, _, err := f.runs.Start(t.Context(), u, w.ChatID, "deleted", "mock-v1", nil)
	if err != nil {
		t.Fatal(err)
	}

	if err := f.projects.Delete(t.Context(), u.ID, w.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := f.runs.Get(t.Context(), u, deleted.ID); !errors.Is(err, agent.ErrRunNotFound) {
		t.Fatalf("deleted run: %v", err)
	}
}

func TestOrdinaryHistoryChangesSupersedeAgentGeneration(t *testing.T) {
	for _, operation := range []string{"send", "edit", "retry"} {
		t.Run(operation, func(t *testing.T) {
			f := newFixture(t)
			u := f.newUser(t)
			w := f.newChat(t, u)

			run, _, err := f.runs.Start(t.Context(), u, w.ChatID, "key-"+operation, "mock-v1", nil)
			if err != nil {
				t.Fatal(err)
			}

			messages, err := f.chats.Messages(t.Context(), u, w.ChatID)
			if err != nil {
				t.Fatal(err)
			}

			switch operation {
			case "send":
				_, err = f.chats.Send(t.Context(), u, w.ChatID, "next", "send-key")
			case "edit":
				_, err = f.chats.Edit(t.Context(), u, w.ChatID, messages[0].ID, "edited", "edit-key")
			case "retry":
				_, err = f.chats.Retry(t.Context(), u, w.ChatID, messages[0].ID, "retry-key")
			}

			if err != nil {
				t.Fatal(err)
			}

			stale, err := f.runs.Finalize(t.Context(), u, run.ID, "succeeded", "must not publish")
			if err != nil || stale.Status != "superseded" {
				t.Fatalf("run=%+v err=%v", stale, err)
			}

			messages, err = f.chats.Messages(t.Context(), u, w.ChatID)
			if err != nil {
				t.Fatal(err)
			}

			for _, message := range messages {
				if message.Content == "must not publish" {
					t.Fatal("stale result entered Chat history")
				}
			}
		})
	}
}

func TestFailedAttemptKeepsSafeOutcomeWithoutSerializingError(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)

	run, _, err := f.runs.Start(t.Context(), u, w.ChatID, "failure", "mock-v1", nil)
	if err != nil {
		t.Fatal(err)
	}

	invocationID, attemptID := uuid.New(), uuid.New()

	request := ai.InvocationRequest{InvocationID: invocationID.String(), AttemptID: attemptID.String()}
	result := ai.InvocationResult{
		InvocationID: request.InvocationID, AttemptID: request.AttemptID,
		Stop: ai.StopFailed, Err: errors.New("secret provider detail"),
	}
	if _, err := f.runs.RecordAttempt(t.Context(), u, run.ID, invocationID, attemptID, 1,
		request, result, result.Err); err != nil {
		t.Fatal(err)
	}

	var (
		outcome, failure string
		persisted        []byte
	)
	if err := f.pool.QueryRow(t.Context(), `SELECT outcome, failure_code, result FROM agent_attempts WHERE id = $1`, attemptID).
		Scan(&outcome, &failure, &persisted); err != nil {
		t.Fatal(err)
	}

	if outcome != "failed" || failure != "provider_error" || persisted != nil {
		t.Fatalf("outcome=%s failure=%s result=%s", outcome, failure, persisted)
	}

	if replay, err := f.runs.RecordAttempt(t.Context(), u, run.ID, invocationID, attemptID, 1,
		request, result, result.Err); err != nil || !replay {
		t.Fatalf("failed attempt replay: replay=%v err=%v", replay, err)
	}
}

func recordToolAttempt(
	t *testing.T,
	f fixture,
	u user.User,
	run agent.Run,
	step int16,
	invocationID, attemptID uuid.UUID,
	calls int,
) (bool, error) {
	t.Helper()

	request := ai.InvocationRequest{
		InvocationID: invocationID.String(), AttemptID: attemptID.String(),
		Messages: []ai.InvocationMessage{{Role: ai.RoleUser, Content: "prompt"}},
	}
	result := ai.InvocationResult{
		InvocationID: invocationID.String(), AttemptID: attemptID.String(), Stop: ai.StopToolCalls,
		Usage: ai.Usage{Certainty: ai.UsageFinal}, ToolCalls: make([]ai.ToolCall, calls),
	}
	for i := range calls {
		result.ToolCalls[i] = ai.ToolCall{
			ID:        uuid.NewSHA1(attemptID, []byte(string(rune(i+1)))).String(),
			Name:      "lookup",
			Arguments: json.RawMessage(`{"n":1}`),
		}
	}

	return f.runs.RecordAttempt(t.Context(), u, run.ID, invocationID, attemptID, step, request, result, nil)
}

func TestToolCallBudgetAcrossStepsAndReplayAtCap(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)

	run, _, err := f.runs.Start(t.Context(), u, w.ChatID, "tool-cap", "mock-v1", nil)
	if err != nil {
		t.Fatal(err)
	}

	inv1, attempt1 := uuid.New(), uuid.New()
	if replay, err := recordToolAttempt(t, f, u, run, 1, inv1, attempt1, 3); err != nil || replay {
		t.Fatalf("step 1: replay=%v err=%v", replay, err)
	}

	inv2, attempt2 := uuid.New(), uuid.New()
	if replay, err := recordToolAttempt(t, f, u, run, 2, inv2, attempt2, 1); err != nil || replay {
		t.Fatalf("step 2: replay=%v err=%v", replay, err)
	}

	if replay, err := recordToolAttempt(t, f, u, run, 2, inv2, attempt2, 1); err != nil || !replay {
		t.Fatalf("exact cap replay: replay=%v err=%v", replay, err)
	}

	request := ai.InvocationRequest{
		InvocationID: inv2.String(),
		AttemptID:    attempt2.String(),
		Messages:     []ai.InvocationMessage{{Role: ai.RoleUser, Content: "prompt"}},
	}
	altered := ai.InvocationResult{
		InvocationID: inv2.String(),
		AttemptID:    attempt2.String(),
		Stop:         ai.StopToolCalls,
		Usage: ai.Usage{
			Certainty: ai.UsageFinal,
		},
		ToolCalls: []ai.ToolCall{{ID: uuid.NewString(), Name: "lookup", Arguments: json.RawMessage(`{"n":2}`)}},
	}
	if _, err := f.runs.RecordAttempt(
		t.Context(),
		u,
		run.ID,
		inv2,
		attempt2,
		2,
		request,
		altered,
		nil,
	); !errors.Is(
		err,
		agent.ErrIdentityMismatch,
	) {
		t.Fatalf("altered replay: %v", err)
	}

	// A separate run proves the two-step aggregate rejects overflow instead of resetting per step.
	run2, _, err := f.runs.Start(t.Context(), u, w.ChatID, "tool-overflow", "mock-v1", nil)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := recordToolAttempt(t, f, u, run2, 1, uuid.New(), uuid.New(), 3); err != nil {
		t.Fatal(err)
	}

	if _, err := recordToolAttempt(
		t,
		f,
		u,
		run2,
		2,
		uuid.New(),
		uuid.New(),
		2,
	); !errors.Is(
		err,
		agent.ErrInvalidRequest,
	) {
		t.Fatalf("two-step overflow: %v", err)
	}

	var attempts int
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_attempts WHERE run_id = $1`, run2.ID).
		Scan(&attempts); err != nil ||
		attempts != 1 {
		t.Fatalf("overflow persisted attempt: count=%d err=%v", attempts, err)
	}
}

func TestAttemptIdentityAndLosslessJSONReplay(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)

	run, _, err := f.runs.Start(t.Context(), u, w.ChatID, "attempt-identity", "mock-v1", nil)
	if err != nil {
		t.Fatal(err)
	}

	invocationID, firstAttempt, secondAttempt := uuid.New(), uuid.New(), uuid.New()

	makeRequest := func(attempt uuid.UUID) ai.InvocationRequest {
		return ai.InvocationRequest{
			InvocationID: invocationID.String(),
			AttemptID:    attempt.String(),
			Messages:     []ai.InvocationMessage{{Role: ai.RoleUser, Content: "same"}},
		}
	}
	makeResult := func(attempt uuid.UUID, arguments string) ai.InvocationResult {
		return ai.InvocationResult{
			InvocationID: invocationID.String(),
			AttemptID:    attempt.String(),
			Stop:         ai.StopToolCalls,
			Usage: ai.Usage{
				Certainty: ai.UsageFinal,
			},
			ToolCalls: []ai.ToolCall{{ID: "call", Name: "lookup", Arguments: json.RawMessage(arguments)}},
		}
	}
	if replay, err := f.runs.RecordAttempt(
		t.Context(),
		u,
		run.ID,
		invocationID,
		firstAttempt,
		1,
		makeRequest(firstAttempt),
		makeResult(firstAttempt, `{"z":9007199254740993,"a":1}`),
		nil,
	); err != nil ||
		replay {
		t.Fatalf("first attempt: replay=%v err=%v", replay, err)
	}

	if replay, err := f.runs.RecordAttempt(
		t.Context(),
		u,
		run.ID,
		invocationID,
		firstAttempt,
		1,
		makeRequest(firstAttempt),
		makeResult(firstAttempt, `{"a":1,"z":9007199254740993}`),
		nil,
	); err != nil ||
		!replay {
		t.Fatalf("reordered exact replay: replay=%v err=%v", replay, err)
	}

	if _, err := f.runs.RecordAttempt(
		t.Context(),
		u,
		run.ID,
		invocationID,
		firstAttempt,
		1,
		makeRequest(firstAttempt),
		makeResult(firstAttempt, `{"a":1,"z":9007199254740992}`),
		nil,
	); !errors.Is(
		err,
		agent.ErrIdentityMismatch,
	) {
		t.Fatalf("large integer mismatch: %v", err)
	}

	if replay, err := f.runs.RecordAttempt(
		t.Context(),
		u,
		run.ID,
		invocationID,
		secondAttempt,
		1,
		makeRequest(secondAttempt),
		makeResult(secondAttempt, `{"z":9007199254740993,"a":1}`),
		nil,
	); err != nil ||
		replay {
		t.Fatalf("second actual attempt for same logical request: replay=%v err=%v", replay, err)
	}

	thirdAttempt := uuid.New()
	if _, err := f.runs.RecordAttempt(
		t.Context(),
		u,
		run.ID,
		invocationID,
		thirdAttempt,
		1,
		makeRequest(thirdAttempt),
		makeResult(thirdAttempt, `{"z":9007199254740993,"a":1}`),
		nil,
	); !errors.Is(
		err,
		agent.ErrInvalidRequest,
	) {
		t.Fatalf("third actual model attempt: %v", err)
	}
}

type lostCommitConn struct {
	net.Conn
	drop     *atomic.Bool
	commits  *atomic.Int32
	ordinal  int32
	awaiting bool
}

func (c *lostCommitConn) Write(p []byte) (int, error) {
	if bytes.Contains(bytes.ToLower(p), []byte("commit")) {
		if c.ordinal > 0 {
			c.awaiting = c.commits.Add(1) == c.ordinal
		} else {
			c.awaiting = c.drop.CompareAndSwap(false, true)
		}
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

func TestFinalizeReconcilesLostCommitAcknowledgement(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)

	run, _, err := f.runs.Start(t.Context(), u, w.ChatID, "lost-finalize-ack", "mock-v1", nil)
	if err != nil {
		t.Fatal(err)
	}

	cfg := f.pool.Config()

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

	service := agent.NewService(pool, f.chats)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	final, err := service.Finalize(ctx, u, run.ID, "succeeded", "answer")
	if err != nil || final.Status != "succeeded" || !dropped.Load() {
		t.Fatalf("lost COMMIT ack: final=%+v dropped=%v err=%v", final, dropped.Load(), err)
	}

	messages, err := f.chats.Messages(t.Context(), u, w.ChatID)
	if err != nil || len(messages) != 2 || messages[1].Content != "answer" {
		t.Fatalf("messages=%+v err=%v", messages, err)
	}
}

func TestRunOperationsPropagateDatabaseFailures(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)

	run, _, err := f.runs.Start(t.Context(), u, w.ChatID, "db-failure", "mock-v1", nil)
	if err != nil {
		t.Fatal(err)
	}

	f.pool.Close()

	if _, err := f.runs.Get(t.Context(), u, run.ID); err == nil || errors.Is(err, agent.ErrRunNotFound) {
		t.Fatalf("Get infrastructure failure was masked: %v", err)
	}

	invocationID, attemptID := uuid.New(), uuid.New()

	request := ai.InvocationRequest{InvocationID: invocationID.String(), AttemptID: attemptID.String()}
	result := ai.InvocationResult{
		InvocationID: invocationID.String(),
		AttemptID:    attemptID.String(),
		Stop:         ai.StopFinal,
		Usage:        ai.Usage{Certainty: ai.UsageFinal},
	}
	if _, err := f.runs.RecordAttempt(
		t.Context(),
		u,
		run.ID,
		invocationID,
		attemptID,
		1,
		request,
		result,
		nil,
	); err == nil ||
		errors.Is(err, agent.ErrRunNotFound) {
		t.Fatalf("RecordAttempt infrastructure failure was masked: %v", err)
	}

	if _, err := f.runs.Finalize(
		t.Context(),
		u,
		run.ID,
		"succeeded",
		"answer",
	); err == nil ||
		errors.Is(err, agent.ErrRunNotFound) {
		t.Fatalf("Finalize infrastructure failure was masked: %v", err)
	}
}
