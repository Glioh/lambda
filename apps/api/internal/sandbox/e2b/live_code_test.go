package e2b

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/sandbox"
)

func TestE2BLiveCodeTransport(t *testing.T) {
	if os.Getenv("LAMBDA_E2B_CODE_SMOKE") != "1" {
		t.Skip("set LAMBDA_E2B_CODE_SMOKE=1 with authorized E2B_API_KEY")
	}

	a, err := New(Options{APIKey: os.Getenv("E2B_API_KEY")})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(a.CloseIdleConnections)

	tags := map[string]string{
		sandbox.TagRunID: uuid.NewString(),
		sandbox.TagUser:  uuid.NewString(),
		sandbox.TagEnv:   "code-transport-" + uuid.NewString(),
	}

	inst, err := a.Create(
		t.Context(),
		sandbox.CreateSpec{
			TemplateID: pinnedBaseTemplate,
			CPUCount:   2,
			MemoryMB:   512,
			Timeout:    60 * time.Second,
			Tags:       tags,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		if err := a.Destroy(ctx, inst.ID); err != nil {
			t.Error(err)
		}

		left, err := a.List(ctx, tags)
		if err != nil || len(left) != 0 {
			t.Errorf("cleanup remaining=%d error=%v", len(left), err)
		}
	})

	var pending string

	replies := 0
	res, err := a.Exec(t.Context(), inst.ID, sandbox.ExecSpec{
		Tag:            uuid.NewString(),
		Timeout:        10 * time.Second,
		MaxOutputBytes: 1024,
		Command:        `node -e 'const fs=require("node:fs"); fs.writeSync(1,"ready\n"); const b=Buffer.alloc(64);const n=fs.readSync(0,b,0,64,null);fs.writeSync(1,process.version+":"+b.subarray(0,n).toString());'`,
		Exchange: func(_ context.Context, kind sandbox.OutputStream, chunk []byte) ([]byte, error) {
			if kind == sandbox.Stdout {
				pending += string(chunk)
			}

			if replies == 0 && strings.Contains(pending, "ready\n") {
				replies++
				return []byte("host-response\n"), nil
			}

			return nil, nil
		},
	})
	if err != nil || res.Outcome != sandbox.OutcomeCompleted || res.ExitCode != 0 || replies != 1 ||
		!strings.Contains(string(res.Stdout), ":host-response\n") {
		t.Fatalf(
			"transport outcome=%s exit=%d replies=%d err=%v stderr=%q",
			res.Outcome,
			res.ExitCode,
			replies,
			err,
			res.Stderr,
		)
	}

	t.Logf("evidence: runtime_and_roundtrip=%q", res.Stdout)
}
