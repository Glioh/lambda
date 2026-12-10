package agent_test

import (
	"testing"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/agent"
)

func TestMasterKillCancelsActiveRequestOwner(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	workspace := f.newChat(t, u)
	run := startRun(t, f, u, workspace.ChatID, "kill-active", "wait for cancellation")
	entered := make(chan struct{})
	done := make(chan error, 1)

	go func() {
		_, err := execute(t, f, u, run, "kill-active", "wait for cancellation", waitForCancelModel{entered: entered})
		done <- err
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("model did not enter")
	}

	f.runs.SetControls(agent.Controls{Disabled: true})

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("master kill did not join execution")
	}

	state, err := f.runs.Get(t.Context(), u, run.ID)
	if err != nil || state.Status != "cancelled" {
		t.Fatalf("kill outcome: %+v %v", state, err)
	}

	if f.runs.Operations().Active != 0 {
		t.Fatal("active metric leaked")
	}
}
