//nolint:wsl_v5 // Small writer-fault assertions stay readable as one test.
package httpapi

import (
	"errors"
	"net/http"
	"testing"
	"time"
)

type deadlineWriter struct {
	deadline time.Time
	writeErr error
	flushErr error
}

func (*deadlineWriter) Header() http.Header { return make(http.Header) }
func (*deadlineWriter) WriteHeader(int)     {}
func (w *deadlineWriter) Write(p []byte) (int, error) {
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return len(p), nil
}
func (w *deadlineWriter) SetWriteDeadline(v time.Time) error { w.deadline = v; return nil }
func (w *deadlineWriter) FlushError() error                  { return w.flushErr }

func TestWriteAgentEventBoundsPayloadAndTransportWrites(t *testing.T) {
	writer := &deadlineWriter{}
	controller := http.NewResponseController(writer)
	writer.writeErr = errors.New("slow write timed out")
	if writeAgentEvent(writer, controller, "agent.state.v1", map[string]string{"status": "running"}) {
		t.Fatal("expired write was accepted")
	}
	if writer.deadline.Before(time.Now()) || writer.deadline.After(time.Now().Add(6*time.Second)) {
		t.Fatalf("write deadline not bounded: %s", writer.deadline)
	}

	writer.writeErr = nil
	writer.flushErr = errors.New("broken flush")
	if writeAgentEvent(writer, controller, "agent.state.v1", map[string]string{"status": "running"}) {
		t.Fatal("flush failure was ignored")
	}

	writer.flushErr = nil
	if writeAgentEvent(
		writer,
		controller,
		"agent.state.v1",
		map[string]string{"result": string(make([]byte, 128<<10))},
	) {
		t.Fatal("oversized event was accepted")
	}
	if writeAgentEvent(writer, controller, "agent.state.v1", func() {}) {
		t.Fatal("unserializable event was accepted")
	}
}
