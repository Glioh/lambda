package e2b

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/e2b/internal/envd/process"
)

func TestExchangeFailureAndInputCapKillTheProcess(t *testing.T) {
	for _, name := range []string{"callback_failure", "input_cap"} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			inst := h.create(t)
			h.envd.script = func(_ context.Context, req *process.StartRequest, send func(*process.ProcessEvent) error, _ <-chan struct{}) error {
				if !req.GetStdin() {
					t.Error("stdin was not enabled")
				}

				if err := send(stdout([]byte("request\n"))); err != nil {
					return err
				}

				return send(end(0))
			}
			s := spec("rpc")
			s.Exchange = func(context.Context, sandbox.OutputStream, []byte) ([]byte, error) {
				if name == "callback_failure" {
					return nil, errors.New("secret callback detail")
				}

				return bytes.Repeat([]byte("x"), s.MaxOutputBytes+1), nil
			}

			_, err := h.adapter.Exec(t.Context(), inst.ID, s)
			if err == nil || len(h.envd.signalList()) != 1 {
				t.Fatalf("err=%v signals=%v", err, h.envd.signalList())
			}

			if bytes.Contains([]byte(err.Error()), []byte("secret callback detail")) {
				t.Fatal("callback payload leaked")
			}
		})
	}
}
