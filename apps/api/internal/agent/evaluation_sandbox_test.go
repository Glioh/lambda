package agent

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/sandboxtest"
)

type evaluationSandboxEvent struct {
	At          string                `json:"at_utc"`
	Stage       string                `json:"stage"`
	Class       string                `json:"error_class,omitempty"`
	DurationMS  int64                 `json:"duration_ms"`
	Outcome     sandbox.ExecOutcome   `json:"outcome,omitempty"`
	ExitCode    int                   `json:"exit_code,omitempty"`
	Calls       []evaluationCallTrace `json:"nested_calls,omitempty"`
	Operation   string                `json:"operation,omitempty"`
	SelectedIDs []string              `json:"selected_ids,omitempty"`
	Bytes       int                   `json:"frame_bytes,omitempty"`
}

// Only the paid test runner installs this decorator. Commands, capabilities, vendor
// response text and output streams are never retained.
type evaluationSandbox struct {
	sandbox.Provider
	mu         sync.Mutex
	events     []evaluationSandboxEvent
	creates    int
	maxCreates int
}

func (p *evaluationSandbox) record(event evaluationSandboxEvent) {
	event.At = time.Now().UTC().Format(time.RFC3339Nano)

	p.mu.Lock()
	defer p.mu.Unlock()

	p.events = append(p.events, event)
}

func TestEvaluationSandboxVMCap(t *testing.T) {
	p := &evaluationSandbox{Provider: &sandboxtest.Fake{}, maxCreates: 1}
	if _, err := p.Create(t.Context(), sandbox.CreateSpec{}); err != nil {
		t.Fatal(err)
	}

	if _, err := p.Create(t.Context(), sandbox.CreateSpec{}); err == nil {
		t.Fatal("VM cap admitted another allocation")
	}

	if p.creates != 1 {
		t.Fatal("unexpected create count")
	}
}

func (p *evaluationSandbox) drain() []evaluationSandboxEvent {
	p.mu.Lock()
	defer p.mu.Unlock()

	events := p.events
	p.events = nil

	return events
}

func (p *evaluationSandbox) Create(ctx context.Context, spec sandbox.CreateSpec) (sandbox.Instance, error) {
	p.mu.Lock()
	if p.maxCreates > 0 && p.creates >= p.maxCreates {
		p.mu.Unlock()
		return sandbox.Instance{}, &sandbox.ProviderError{Op: "create", Class: "diagnostic_vm_budget", Definite: true}
	}

	p.creates++
	p.mu.Unlock()

	start := time.Now()
	instance, err := p.Provider.Create(ctx, spec)
	p.record(
		evaluationSandboxEvent{
			Stage:      "create",
			Class:      sandbox.ErrorClass(err),
			DurationMS: time.Since(start).Milliseconds(),
		},
	)

	return instance, err
}

func (p *evaluationSandbox) Destroy(ctx context.Context, id string) error {
	start := time.Now()
	err := p.Provider.Destroy(ctx, id)
	p.record(
		evaluationSandboxEvent{
			Stage:      "destroy",
			Class:      sandbox.ErrorClass(err),
			DurationMS: time.Since(start).Milliseconds(),
		},
	)

	return err
}

func (p *evaluationSandbox) Exec(ctx context.Context, id string, spec sandbox.ExecSpec) (sandbox.ExecResult, error) {
	start := time.Now()
	exchange := spec.Exchange

	var pending []byte

	if exchange != nil {
		spec.Exchange = func(ctx context.Context, stream sandbox.OutputStream, chunk []byte) ([]byte, error) {
			if stream == sandbox.Stdout {
				pending = p.captureFrames(pending, chunk)
			}

			reply, err := exchange(ctx, stream, chunk)
			if err != nil {
				p.record(evaluationSandboxEvent{Stage: "bridge", Class: sandbox.ErrorClass(err)})
			}

			return reply, err
		}
	}

	result, err := p.Provider.Exec(ctx, id, spec)
	p.record(
		evaluationSandboxEvent{
			Stage:      "exec",
			Class:      sandbox.ErrorClass(err),
			DurationMS: time.Since(start).Milliseconds(),
			Outcome:    result.Outcome,
			ExitCode:   result.ExitCode,
		},
	)

	return result, err
}

// Frame boundaries may span chunks. Bound capture independently of execution.
func (p *evaluationSandbox) captureFrames(pending, chunk []byte) []byte {
	if len(pending)+len(chunk) > codeTranscriptLimit {
		return nil
	}

	pending = append(pending, chunk...)
	for {
		index := bytes.IndexByte(pending, '\n')
		if index < 0 {
			return pending
		}

		var frame codeFrame
		if strictCodeJSON(pending[:index], &frame) == nil && frame.Operation == "invoke" {
			p.record(
				evaluationSandboxEvent{
					Stage: "nested_call",
					Calls: []evaluationCallTrace{
						traceEvaluationCall(ai.ToolCall{Name: frame.Name, Arguments: frame.Arguments}),
					},
				},
			)
		}

		operation := "unknown"

		switch frame.Operation {
		case "invoke", "discover", "schema", "return", "error":
			operation = frame.Operation
		}

		event := evaluationSandboxEvent{Stage: "guest_frame", Operation: operation, Bytes: index}
		if operation == "return" {
			event.SelectedIDs = evaluationSelectedIDs(string(frame.Value))
		}

		p.record(event)

		pending = pending[index+1:]
	}
}
