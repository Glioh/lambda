package sandbox_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/sandboxtest"
)

func TestConfinePath(t *testing.T) {
	good := map[string]string{
		"a.txt":       sandbox.OutputRoot + "/a.txt",
		"dir/b.csv":   sandbox.OutputRoot + "/dir/b.csv",
		"naïve/ü.txt": sandbox.OutputRoot + "/naïve/ü.txt",
		"a b.txt":     sandbox.OutputRoot + "/a b.txt",
	}

	for rel, want := range good {
		if got, err := sandbox.ConfinePath(sandbox.OutputRoot, rel); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", rel, got, err, want)
		}
	}

	for _, rel := range []string{
		"", "/", "/etc/passwd", "..", "../x", "a/../x", "a/..", "./a", "a/./b", "a//b", "a/", "%2e%2e/x", "a%2fb",
		`a\b`, "a\x00b", "a\nb", "a\x7fb", "\xff\xfe", strings.Repeat("a", 256), strings.Repeat("x/", 9) + "y",
		strings.Repeat("a/", 300),
	} {
		if got, err := sandbox.ConfinePath(sandbox.OutputRoot, rel); !errors.Is(err, sandbox.ErrInvalidPath) {
			t.Errorf("%q accepted as %q", rel, got)
		}
	}
}

func TestTransfersRejectExpiredSandbox(t *testing.T) {
	for _, operation := range []string{"write", "read"} {
		t.Run(operation, func(t *testing.T) {
			f := newFixture(t)
			_, run := f.newRun(t)
			provider := sandboxtest.NewFiles()

			svc, err := sandbox.NewService(f.pool, provider, sandbox.Config{
				TemplateID: "tmpl_pinned", ConfigVersion: "test", Env: "test",
			}, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}

			if _, err := svc.WriteInput(t.Context(), run.ID, "a.txt", []byte("data")); err != nil {
				t.Fatal(err)
			}

			if _, err := f.pool.Exec(
				t.Context(),
				`UPDATE sandbox_allocations SET expires_at=now()-interval '1 second' WHERE run_id=$1`,
				run.ID,
			); err != nil {
				t.Fatal(err)
			}

			if operation == "write" {
				_, err = svc.WriteInput(t.Context(), run.ID, "b.txt", []byte("data"))
			} else {
				_, err = svc.OpenOutput(t.Context(), run.ID, "a.txt")
			}

			if !errors.Is(err, sandbox.ErrSandboxExpired) {
				t.Fatalf("expired transfer: %v", err)
			}

			allocation, err := svc.Allocation(t.Context(), run.ID)
			if err != nil || allocation.State != "destroyed" {
				t.Fatalf("expired allocation: %+v, %v", allocation, err)
			}
		})
	}
}

func TestCancelledFileStreamTearsDown(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)
	provider := sandboxtest.NewFiles()

	svc, err := sandbox.NewService(f.pool, provider, sandbox.Config{
		TemplateID: "tmpl_pinned", ConfigVersion: "test", Env: "test",
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := svc.WriteInput(t.Context(), run.ID, "a.txt", []byte("data")); err != nil {
		t.Fatal(err)
	}

	allocation, err := svc.Allocation(t.Context(), run.ID)
	if err != nil {
		t.Fatal(err)
	}

	provider.SeedDir(allocation.ProviderSandboxID, sandbox.OutputRoot)
	provider.Seed(allocation.ProviderSandboxID, sandbox.OutputRoot+"/a.txt", []byte("data"))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	file, err := svc.OpenOutput(ctx, run.ID, "a.txt")
	if err != nil {
		t.Fatal(err)
	}

	cancel()

	if _, err := file.Body.Read(make([]byte, 4)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled read: %v", err)
	}

	if err := file.Body.Close(); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled close: %v", err)
	}

	_ = file.Body.Close() // closing twice must not release run state twice

	allocation, err = svc.Allocation(t.Context(), run.ID)
	if err != nil || allocation.State != "destroyed" {
		t.Fatalf("cancelled allocation: %+v, %v", allocation, err)
	}
}
