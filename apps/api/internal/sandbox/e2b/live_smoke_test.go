package e2b

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/sandbox"
)

// pinnedBaseTemplate is the `base` template ID measured in the AH0.3 spike (envd 0.12.1).
const pinnedBaseTemplate = "rki5dems9wqfm4r03t7g"

// TestE2BLiveSmoke is the opt-in compatibility gate against the real service: create, run a
// command, hit the output cap, time out, cancel, destroy and verify the sandbox is gone. It
// makes ordinary functional calls only (no adversarial probing, see ADR 0015) and costs a few
// cents at most. It prints only redacted evidence: the sandbox ID, durations and byte counts.
//
//	cd apps/api
//	LAMBDA_E2B_SMOKE=1 E2B_API_KEY=... go test -count=1 -v -run '^TestE2BLiveSmoke$' ./internal/sandbox/e2b
//
// E2B_TEMPLATE_ID overrides the pinned base template ID.
func TestE2BLiveSmoke(t *testing.T) {
	key := os.Getenv("E2B_API_KEY")
	if os.Getenv("LAMBDA_E2B_SMOKE") != "1" || key == "" {
		t.Skip("set LAMBDA_E2B_SMOKE=1 and E2B_API_KEY to run the live E2B smoke test")
	}

	template := os.Getenv("E2B_TEMPLATE_ID")
	if template == "" {
		template = pinnedBaseTemplate
	}

	a, err := New(Options{APIKey: key})
	if err != nil {
		t.Fatal(err)
	}

	// Registered first so it runs last: idle keep-alive connections are not leaks.
	t.Cleanup(a.CloseIdleConnections)

	runID := uuid.NewString()
	tags := map[string]string{sandbox.TagRunID: runID, sandbox.TagUser: uuid.NewString(), sandbox.TagEnv: "smoke"}

	t0 := time.Now()

	inst, err := a.Create(t.Context(), sandbox.CreateSpec{
		TemplateID: template, CPUCount: 2, MemoryMB: 512, Timeout: 90 * time.Second, Tags: tags,
		IdempotencyKey: uuid.NewString(),
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	t.Logf(
		"evidence: sandbox_id=%s create_ms=%d cpu=%d mem_mb=%d",
		inst.ID,
		time.Since(t0).Milliseconds(),
		inst.CPUCount,
		inst.MemoryMB,
	)

	destroyed := false

	t.Cleanup(func() {
		if destroyed {
			return
		}

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		if err := a.Destroy(ctx, inst.ID); err != nil {
			t.Errorf("CLEANUP FAILED, destroy sandbox %s manually: %v", inst.ID, err)
		}
	})

	info, err := a.Inspect(t.Context(), inst.ID)
	if err != nil || !info.Running || info.Tags[sandbox.TagRunID] != runID {
		t.Fatalf("inspect: %+v, %v", info, err)
	}

	t.Logf(
		"evidence: inspect running=%t profile_reported=%t restricted=%t",
		info.Running,
		info.ProfileReported,
		info.Restricted,
	)

	if info.ProfileReported && !info.Restricted {
		t.Fatalf("provider reports a profile that is not the accepted restricted profile")
	}

	run := func(ctx context.Context, name string, spec sandbox.ExecSpec) sandbox.ExecResult {
		start := time.Now()

		res, err := a.Exec(ctx, inst.ID, spec)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		t.Logf(
			"evidence: %s outcome=%s exit=%d stdout_bytes=%d stderr_bytes=%d kill_failed=%t ms=%d",
			name,
			res.Outcome,
			res.ExitCode,
			len(res.Stdout),
			len(res.Stderr),
			res.KillFailed,
			time.Since(start).Milliseconds(),
		)

		return res
	}

	echo := run(
		t.Context(),
		"echo",
		sandbox.ExecSpec{
			Tag:            "smoke-echo",
			Command:        "echo lambda-smoke",
			Timeout:        20 * time.Second,
			MaxOutputBytes: 1024,
		},
	)
	if echo.Outcome != sandbox.OutcomeCompleted || echo.ExitCode != 0 ||
		!bytes.Equal(echo.Stdout, []byte("lambda-smoke\n")) {
		t.Fatalf("echo result = %+v", echo)
	}

	// File transfer through the real envd file API: host writes an input, the guest copies it to
	// the output root and adds a symlink, and the host stats and reads back what is allowed.
	payload := []byte("lambda-transfer-smoke\n")
	if err := a.WriteFile(t.Context(), inst.ID, sandbox.InputRoot+"/in.txt", payload); err != nil {
		t.Fatalf("write_file: %v", err)
	}

	prep := run(t.Context(), "prepare_output", sandbox.ExecSpec{
		Tag: "smoke-prep", Timeout: 20 * time.Second, MaxOutputBytes: 1024,
		Command: "mkdir -p " + sandbox.OutputRoot + " && cp " + sandbox.InputRoot + "/in.txt " + sandbox.OutputRoot +
			"/out.txt && ln -s /etc/hostname " + sandbox.OutputRoot + "/link.txt",
	})
	if prep.Outcome != sandbox.OutcomeCompleted || prep.ExitCode != 0 {
		t.Fatalf("prepare_output result = %+v", prep)
	}

	for path, want := range map[string]sandbox.FileInfo{
		sandbox.OutputRoot + "/out.txt":  {Type: sandbox.FileRegular, Size: int64(len(payload))},
		sandbox.OutputRoot:               {Type: sandbox.FileDirectory},
		sandbox.OutputRoot + "/link.txt": {Type: sandbox.FileSymlink},
	} {
		got, err := a.StatFile(t.Context(), inst.ID, path)
		if err != nil || got.Type != want.Type || want.Type == sandbox.FileRegular && got.Size != want.Size {
			t.Fatalf("stat %s = %+v, %v; want %+v", path, got, err, want)
		}
	}

	body, err := a.OpenFile(t.Context(), inst.ID, sandbox.OutputRoot+"/out.txt")
	if err != nil {
		t.Fatalf("open_file: %v", err)
	}

	back, _ := io.ReadAll(body)
	_ = body.Close()

	if !bytes.Equal(back, payload) {
		t.Fatalf("round trip = %q", back)
	}

	t.Logf("evidence: file_transfer round_trip_bytes=%d symlink_reported=true", len(back))

	capped := run(t.Context(), "output_cap", sandbox.ExecSpec{
		Tag: "smoke-cap", Command: "yes lambda-cap", Timeout: 20 * time.Second, MaxOutputBytes: 4096,
	})
	if capped.Outcome != sandbox.OutcomeTooLarge || len(capped.Stdout)+len(capped.Stderr) != 4096 || capped.KillFailed {
		t.Fatalf(
			"cap result: outcome=%s bytes=%d kill_failed=%t",
			capped.Outcome,
			len(capped.Stdout)+len(capped.Stderr),
			capped.KillFailed,
		)
	}

	timedOut := run(
		t.Context(),
		"timeout",
		sandbox.ExecSpec{Tag: "smoke-timeout", Command: "sleep 60", Timeout: 2 * time.Second, MaxOutputBytes: 1024},
	)
	if timedOut.Outcome != sandbox.OutcomeTimeout || timedOut.KillFailed {
		t.Fatalf("timeout result = %+v", timedOut)
	}

	cctx, stop := context.WithCancel(t.Context())
	defer stop()

	time.AfterFunc(2*time.Second, stop)

	cancelled := run(
		cctx,
		"cancel",
		sandbox.ExecSpec{Tag: "smoke-cancel", Command: "sleep 61", Timeout: 20 * time.Second, MaxOutputBytes: 1024},
	)
	if cancelled.Outcome != sandbox.OutcomeCancelled || cancelled.KillFailed {
		t.Fatalf("cancel result = %+v", cancelled)
	}

	// Prove the signals reached the guest: neither sleep survives.
	alive := run(t.Context(), "verify_killed", sandbox.ExecSpec{
		Tag:            "smoke-verify",
		Command:        "pgrep -x sleep >/dev/null && echo alive || echo gone",
		Timeout:        20 * time.Second,
		MaxOutputBytes: 64,
	})
	if string(alive.Stdout) != "gone\n" {
		t.Fatalf("a signalled process is still running in the guest: %q", alive.Stdout)
	}

	t1 := time.Now()

	if err := a.Destroy(t.Context(), inst.ID); err != nil {
		t.Fatalf("destroy: %v", err)
	}

	destroyed = true

	t.Logf("evidence: destroy_ms=%d", time.Since(t1).Milliseconds())

	left, err := a.List(t.Context(), tags)
	if err != nil {
		t.Fatalf("list: %v", err)
	}

	for _, s := range left {
		if s.ID == inst.ID {
			t.Fatalf("sandbox %s is still listed after destroy", inst.ID)
		}
	}

	t.Logf("evidence: gone_from_list=true listed_with_tags=%d total_ms=%d", len(left), time.Since(t0).Milliseconds())
}
