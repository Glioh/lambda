package sandbox_test

import (
	"errors"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/sandbox"
)

func TestSandboxAdmissionKillPreservesCleanup(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)
	f.svc.SetAdmissionDisabled(true)

	if _, err := f.svc.Exec(
		t.Context(),
		run.ID,
		sandbox.ExecRequest{Command: "echo fixture"},
	); !errors.Is(
		err,
		sandbox.ErrSandboxUnavailable,
	) {
		t.Fatalf("disabled exec: %v", err)
	}

	if len(f.fake.Creates()) != 0 {
		t.Fatal("disabled admission created a VM")
	}

	if err := f.svc.ReleaseRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}
}
