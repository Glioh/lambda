// Package sandboxtest provides an in-memory sandbox.Provider for tests of code that uses the
// sandbox boundary. It contacts no service and holds no credentials.
package sandboxtest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/sandbox"
)

// Fake is a Provider with failure injection. Set hooks before use; they are read without
// locking.
type Fake struct {
	// CreateErr, when it returns non-nil, fails Create. Return a *sandbox.ProviderError with
	// Definite=true for a refusal, or a plain error for an unknown outcome.
	CreateErr func() error
	// CreateAnyway makes a failing Create still leave a sandbox behind (unknown outcome).
	CreateAnyway bool
	DestroyErr   func(id string) error
	// OnExec replaces the default exec (echo of the command as stdout).
	OnExec func(ctx context.Context, id string, spec sandbox.ExecSpec) (sandbox.ExecResult, error)

	mu       sync.Mutex
	seq      int
	boxes    map[string]*box
	creates  []sandbox.CreateSpec
	signals  []Signal
	destroys []string
}

// Signal records one Signal call.
type Signal struct {
	ID, Tag string
	Signal  sandbox.Signal
}

type box struct {
	tags    map[string]string
	spec    sandbox.CreateSpec
	expires time.Time
}

// Name implements sandbox.Provider.
func (*Fake) Name() string { return "fake" }

// Create implements sandbox.Provider.
func (f *Fake) Create(_ context.Context, spec sandbox.CreateSpec) (sandbox.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.creates = append(f.creates, spec)

	var failure error
	if f.CreateErr != nil {
		failure = f.CreateErr()
	}

	if failure != nil && !f.CreateAnyway {
		return sandbox.Instance{}, failure
	}

	if f.boxes == nil {
		f.boxes = make(map[string]*box)
	}

	f.seq++
	id := fmt.Sprintf("fake-%d", f.seq)
	tags := make(map[string]string, len(spec.Tags))

	for k, v := range spec.Tags {
		tags[k] = v
	}

	f.boxes[id] = &box{tags: tags, spec: spec, expires: time.Now().Add(spec.Timeout)}

	if failure != nil {
		return sandbox.Instance{}, failure
	}

	return sandbox.Instance{
		ID: id, TemplateID: spec.TemplateID, CPUCount: spec.CPUCount, MemoryMB: spec.MemoryMB,
		ExpiresAt: f.boxes[id].expires,
	}, nil
}

// Exec implements sandbox.Provider.
func (f *Fake) Exec(ctx context.Context, id string, spec sandbox.ExecSpec) (sandbox.ExecResult, error) {
	f.mu.Lock()
	_, ok := f.boxes[id]
	f.mu.Unlock()

	if !ok {
		return sandbox.ExecResult{}, &sandbox.ProviderError{Op: "exec", Class: "not_found", Status: 404}
	}

	if f.OnExec != nil {
		return f.OnExec(ctx, id, spec)
	}

	out := []byte(spec.Command)
	if len(out) > spec.MaxOutputBytes {
		return sandbox.ExecResult{Outcome: sandbox.OutcomeTooLarge, Stdout: out[:spec.MaxOutputBytes]}, nil
	}

	return sandbox.ExecResult{Outcome: sandbox.OutcomeCompleted, Stdout: out}, nil
}

// Inspect implements sandbox.Provider.
func (f *Fake) Inspect(_ context.Context, id string) (sandbox.Info, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	b, ok := f.boxes[id]
	if !ok {
		return sandbox.Info{}, &sandbox.ProviderError{Op: "inspect", Class: "not_found", Status: 404}
	}

	return info(id, b), nil
}

// Signal implements sandbox.Provider.
func (f *Fake) Signal(_ context.Context, id, tag string, sig sandbox.Signal) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.signals = append(f.signals, Signal{ID: id, Tag: tag, Signal: sig})

	return nil
}

// Destroy implements sandbox.Provider.
func (f *Fake) Destroy(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.destroys = append(f.destroys, id)

	if f.DestroyErr != nil {
		if err := f.DestroyErr(id); err != nil {
			return err
		}
	}

	delete(f.boxes, id)

	return nil
}

// List implements sandbox.Provider.
func (f *Fake) List(_ context.Context, tags map[string]string) ([]sandbox.Info, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []sandbox.Info

next:
	for id, b := range f.boxes {
		for k, v := range tags {
			if b.tags[k] != v {
				continue next
			}
		}

		out = append(out, info(id, b))
	}

	return out, nil
}

func info(id string, b *box) sandbox.Info {
	return sandbox.Info{
		ID: id, TemplateID: b.spec.TemplateID, Running: true, Tags: b.tags, ExpiresAt: b.expires,
		CPUCount: b.spec.CPUCount, MemoryMB: b.spec.MemoryMB, Restricted: true, ProfileReported: true,
	}
}

// Live returns the IDs of sandboxes that exist.
func (f *Fake) Live() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	var ids []string
	for id := range f.boxes {
		ids = append(ids, id)
	}

	return ids
}

// Creates returns every Create request seen.
func (f *Fake) Creates() []sandbox.CreateSpec {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]sandbox.CreateSpec(nil), f.creates...)
}

// Signals returns every Signal call seen.
func (f *Fake) Signals() []Signal {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]Signal(nil), f.signals...)
}

// Destroys returns every Destroy call seen, including failed ones.
func (f *Fake) Destroys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.destroys...)
}

// ErrInjected is a plain failure for tests to return from hooks.
var ErrInjected = errors.New("injected failure")
