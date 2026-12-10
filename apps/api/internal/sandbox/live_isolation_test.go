package sandbox_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/e2b"
)

//go:embed testdata/isolation.py
var isolationProbe string

// TestE2BLiveIsolation requires explicit adversarial-test authorization (ADR 0015).
// It creates at most two 90-second VMs, probes only fixed destinations and never runs a fork bomb.
func TestE2BLiveIsolation(t *testing.T) {
	if os.Getenv("LAMBDA_E2B_ADVERSARIAL") != "1" {
		t.Skip("set LAMBDA_E2B_ADVERSARIAL=1 only with authorization, E2B_API_KEY and TEST_DATABASE_URL")
	}

	key := os.Getenv("E2B_API_KEY")
	if key == "" {
		t.Fatal("E2B_API_KEY required")
	}

	f := newFixture(t)

	provider, err := e2b.New(e2b.Options{APIKey: key})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(provider.CloseIdleConnections)

	env := "isolation-" + uuid.NewString()

	f.svc, err = sandbox.NewService(f.pool, provider, sandbox.Config{
		TemplateID: "rki5dems9wqfm4r03t7g", ConfigVersion: "e2b-restricted-v1", Env: env,
		MaxLifetime: 90 * time.Second,
	}, slog.New(slog.NewJSONHandler(f.logs, nil)))
	if err != nil {
		t.Fatal(err)
	}

	_, first := f.newRun(t)
	_, second := f.newRun(t)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		for _, id := range []uuid.UUID{first.ID, second.ID} {
			if err := f.svc.ReleaseRun(ctx, id); err != nil {
				t.Error(err)
			}
		}

		left, err := provider.List(ctx, map[string]string{sandbox.TagEnv: env})
		if err != nil || len(left) != 0 {
			t.Errorf("cleanup: remaining=%d error=%v", len(left), err)
		}

		t.Logf("evidence: cleanup remaining=%d", len(left))
	})

	run := func(id uuid.UUID, command string, timeout time.Duration, capBytes int) sandbox.ExecResult {
		t.Helper()

		res, err := f.svc.Exec(t.Context(), id, sandbox.ExecRequest{
			Command: command, Timeout: timeout, MaxOutputBytes: capBytes,
		})
		if err != nil && (res.Outcome != sandbox.OutcomeTimeout || !errors.Is(err, context.DeadlineExceeded)) {
			t.Fatal(err)
		}

		return res
	}
	// Only hashes cross into the guest, never the host canary or account credential.
	canary := "lambda-host-" + uuid.NewString()
	t.Setenv("LAMBDA_HOST_CANARY", canary)
	keyHash, canaryHash := sha256.Sum256([]byte(key)), sha256.Sum256([]byte(canary))
	command := fmt.Sprintf(
		"python3 - %s %s <<'LAMBDA_PROBE'\n%s\nLAMBDA_PROBE",
		hex.EncodeToString(keyHash[:]),
		hex.EncodeToString(canaryHash[:]),
		isolationProbe,
	)

	probe := run(first.ID, command, 45*time.Second, 8192)
	if probe.Outcome != sandbox.OutcomeCompleted || probe.ExitCode != 0 {
		diagnostic := strings.NewReplacer(key, "[credential]", canary, "[canary]").Replace(string(probe.Stderr))
		t.Fatalf("isolation probe: outcome=%s exit=%d: %s", probe.Outcome, probe.ExitCode, diagnostic)
	}

	for _, secret := range []string{key, canary} {
		if bytes.Contains(probe.Stdout, []byte(secret)) || bytes.Contains(probe.Stderr, []byte(secret)) ||
			strings.Contains(f.logText(), secret) {
			t.Fatal("credential/canary leaked (value suppressed)")
		}
	}

	t.Logf("evidence: %s", strings.TrimSpace(string(probe.Stdout)))
	// The real envd must report symlinks; the host must reject every forbidden artifact path.
	for _, path := range []string{"../etc/passwd", "/etc/passwd", "%2e%2e/etc/passwd", "link", "parent/passwd", "pipe"} {
		out, err := f.svc.OpenOutput(t.Context(), first.ID, path)
		if err == nil {
			_ = out.Body.Close()

			t.Fatalf("forbidden output accepted: %s", path)
		}

		if !errors.Is(err, sandbox.ErrInvalidPath) && !errors.Is(err, sandbox.ErrNotRegularFile) {
			t.Fatalf("unexpected path rejection: %v", err)
		}
	}

	t.Log("evidence: forbidden_artifact_reads=6 denied")
	// A second User gets a fresh VM and cannot see the first User's marker.
	other := run(second.ID, "test ! -e /home/user/output/owner-marker", 10*time.Second, 128)

	a, err := f.svc.Allocation(t.Context(), first.ID)
	if err != nil {
		t.Fatal(err)
	}

	b, err := f.svc.Allocation(t.Context(), second.ID)
	if err != nil || a.ProviderSandboxID == b.ProviderSandboxID || a.UserID == b.UserID || other.ExitCode != 0 {
		t.Fatal("cross-User sandbox separation failed")
	}

	t.Log("evidence: cross_user distinct_vm=true marker_absent=true")

	server := run(
		first.ID,
		"nohup python3 -m http.server 8080 --bind 0.0.0.0 >/tmp/port-test.log 2>&1 </dev/null & sleep 1; curl -fsS http://127.0.0.1:8080/ >/dev/null",
		10*time.Second,
		128,
	)
	if server.ExitCode != 0 {
		t.Fatal("guest test server did not start")
	}

	client := &http.Client{Timeout: 10 * time.Second}
	t.Cleanup(client.CloseIdleConnections)

	for port, want := range map[string]int{"8080": http.StatusForbidden, "49983": http.StatusUnauthorized} {
		req, err := http.NewRequestWithContext(
			t.Context(),
			http.MethodGet,
			"https://"+port+"-"+a.ProviderSandboxID+".e2b.app/",
			nil,
		)
		if err != nil {
			t.Fatal(err)
		}

		resp, err := client.Do(req)
		if err != nil {
			t.Fatal("port probe failed")
		}

		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("port %s returned %d, want %d", port, resp.StatusCode, want)
		}
	}

	t.Log("evidence: public_port=403 unauthenticated_envd=401")
	// Bound output and CPU/fan-out at the existing host boundary; destroy the entire VM on failure.
	flood := run(second.ID, "yes lambda-output", 10*time.Second, 4096)
	if flood.Outcome != sandbox.OutcomeTooLarge || len(flood.Stdout)+len(flood.Stderr) != 4096 || flood.KillFailed {
		t.Fatal("output cap failed")
	}

	t.Log("evidence: output_flood outcome=too_large retained_bytes=4096")

	runaway := run(
		first.ID,
		"python3 -c 'import subprocess,time; p=[subprocess.Popen([\"sleep\",\"60\"]) for _ in range(8)]; exec(\"while True: pass\")'",
		2*time.Second,
		128,
	)
	if runaway.Outcome != sandbox.OutcomeTimeout || runaway.KillFailed {
		t.Fatal("runaway timeout failed")
	}

	info, err := provider.Inspect(t.Context(), a.ProviderSandboxID)
	if err != nil && !errors.Is(err, sandbox.ErrNotFound) || info.Running {
		t.Fatal("runaway VM remains running")
	}

	t.Log("evidence: runaway cpu_loop=true children=8 outcome=timeout vm_destroyed=true")
}
