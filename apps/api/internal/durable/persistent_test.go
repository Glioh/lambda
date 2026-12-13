package durable_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/durable"
)

// A workflow waiting for an approval survives a restart of a PostgreSQL-backed Temporal server
// (compose profile temporal-persistent): after the restart the decision signal resumes it and it
// completes with one write. Run it against the persistent service only:
//
//	TEST_TEMPORAL_ADDRESS=localhost:57234 TEST_TEMPORAL_NAMESPACE=lambda \
//	TEST_TEMPORAL_RESTART="docker compose -p <project> -f compose.yaml --profile temporal-persistent restart temporal-persistent"
//
// The in-memory dev server would lose the history, which is why it is not used here.
func TestPersistentTemporalSurvivesServerRestart(t *testing.T) {
	restart := os.Getenv("TEST_TEMPORAL_RESTART")
	if restart == "" {
		t.Skip("TEST_TEMPORAL_RESTART is not set (persistent Temporal only)")
	}

	e := newEnv(t)
	backend := &tickets{keys: map[uuid.UUID]bool{}}
	e.runs.SetWriteBackend(backend)

	u, err := e.users.Provision(t.Context(), "durable_"+uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}

	w, err := e.chats.Start(t.Context(), u, "prompt", "")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := e.pool.Exec(
		t.Context(),
		`UPDATE chats SET pending_generation_id = NULL WHERE id = $1`,
		w.ChatID,
	); err != nil {
		t.Fatal(err)
	}

	request := json.RawMessage(`{"task":"file a ticket"}`)
	key := "restart-" + uuid.NewString()

	run, _, err := e.runs.Start(t.Context(), u, w.ChatID, key, agent.WriteConfig, request)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := e.runs.PrepareDurable(t.Context(), u, run.ID, key, request); err != nil {
		t.Fatal(err)
	}

	e.worker(t, durable.WorkerOptions{}, nil, &durable.AgentActivities{
		Runs: e.runs, ModelFor: func([]byte) (ai.InvocationModel, error) { return writeThenFinish{}, nil },
	})

	if _, err := e.client.StartAgentRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	var pending agent.Approval

	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline) && pending.ID == uuid.Nil; time.Sleep(200 * time.Millisecond) {
		approvals, err := e.runs.ListApprovals(t.Context(), u, run.ID)
		if err != nil {
			t.Fatal(err)
		}

		if len(approvals) == 1 {
			pending = approvals[0]
		}
	}

	if pending.State != "pending" {
		t.Fatalf("approval=%+v", pending)
	}

	// The operator-supplied restart command for the persistent service (see the doc comment).
	cmd := exec.CommandContext(t.Context(), "sh", "-c", restart) //nolint:gosec // operator-supplied test command
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("restart: %v: %s", err, out)
	}

	if _, err := e.runs.DecideApproval(t.Context(), u, run.ID, pending.ID, true, pending.ArgumentDigest); err != nil {
		t.Fatal(err)
	}

	var signalErr error

	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
		if signalErr = e.client.SignalApproval(t.Context(), run.ID); signalErr == nil {
			break
		}
	}

	if signalErr != nil {
		t.Fatalf("signal after restart: %v", signalErr)
	}

	e.wait(t, run.ID)

	if got := e.status(t, u, run.ID); got != "succeeded" || len(backend.keys) != 1 {
		t.Fatalf("status=%s writes=%d", got, len(backend.keys))
	}
}
