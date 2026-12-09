package e2b

import (
	"context"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
)

// TestE2BLiveOrphanSweep simulates a crash: one adapter creates a tagged sandbox and is dropped
// (its in-memory envd token is gone and nothing records the sandbox), then a Service backed by a
// fresh adapter runs one sweep and must find the sandbox by its lambda_env tag and destroy it.
// The environment label is unique to this run, so no other sandbox can be touched. One sandbox,
// a few seconds, about a cent.
//
//	cd apps/api
//	LAMBDA_E2B_SMOKE=1 E2B_API_KEY=... TEST_DATABASE_URL=... go test -count=1 -v -run '^TestE2BLiveOrphanSweep$' ./internal/sandbox/e2b
func TestE2BLiveOrphanSweep(t *testing.T) {
	key := os.Getenv("E2B_API_KEY")
	if os.Getenv("LAMBDA_E2B_SMOKE") != "1" || key == "" {
		t.Skip("set LAMBDA_E2B_SMOKE=1 and E2B_API_KEY to run the live E2B sweep test")
	}

	template := os.Getenv("E2B_TEMPLATE_ID")
	if template == "" {
		template = pinnedBaseTemplate
	}

	pool := databasetest.New(t)
	env := "sweep-" + uuid.NewString()[:8]

	crashed, err := New(Options{APIKey: key})
	if err != nil {
		t.Fatal(err)
	}

	inst, err := crashed.Create(t.Context(), sandbox.CreateSpec{
		TemplateID:     template,
		CPUCount:       2,
		MemoryMB:       512,
		Timeout:        60 * time.Second,
		IdempotencyKey: uuid.NewString(),
		Tags: map[string]string{
			sandbox.TagRunID: uuid.NewString(),
			sandbox.TagUser:  uuid.NewString(),
			sandbox.TagEnv:   env,
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	crashed.CloseIdleConnections() // the "crashed" process is gone

	t.Logf("evidence: orphan sandbox_id=%s env=%s", inst.ID, env)

	fresh, err := New(Options{APIKey: key})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(fresh.CloseIdleConnections)

	t.Cleanup(func() { // belt and braces: never leave it running if the sweep failed
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		_ = fresh.Destroy(ctx, inst.ID)
	})

	svc, err := sandbox.NewService(pool, fresh, sandbox.Config{
		TemplateID: template, ConfigVersion: "smoke", Env: env,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	res, err := svc.SweepOnce(t.Context())
	if err != nil || res.Orphans != 1 || res.OrphansDestroyed != 1 {
		t.Fatalf("sweep = %+v, %v", res, err)
	}

	left, err := fresh.List(t.Context(), map[string]string{sandbox.TagEnv: env})
	if err != nil || len(left) != 0 {
		t.Fatalf("sandboxes left after the sweep: %v, %v", left, err)
	}

	t.Logf("evidence: orphans=%d destroyed=%d gone_from_list=true", res.Orphans, res.OrphansDestroyed)
}
