// Package storagetest provides a concurrency-safe private object store for domain tests.
package storagetest

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/storage"
)

type (
	object struct {
		metadata storage.Object
		data     []byte
	}
	// Memory implements storage.Store without network access.
	Memory struct {
		mu          sync.Mutex
		objects     map[string]object
		DeleteError error
	}
)

// New returns an empty private object store.
func New() *Memory { return &Memory{objects: make(map[string]object)} }

// UploadURL returns a dummy capability identifying the pending key.
func (*Memory) UploadURL(_ context.Context, key, mime string, _ int64) (storage.Upload, error) {
	return storage.Upload{
		URL:     "https://objects.invalid/" + key,
		Headers: http.Header{"Content-Type": []string{mime}},
	}, nil
}

// ReadURL returns a dummy read capability.
func (*Memory) ReadURL(_ context.Context, key string, _ time.Time) (string, error) {
	return "https://objects.invalid/" + key, nil
}

// Head returns stored metadata.
func (m *Memory) Head(_ context.Context, key string) (storage.Object, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	o, ok := m.objects[key]
	if !ok {
		return storage.Object{}, errors.New("object not found")
	}

	return o.metadata, nil
}

// Get returns bounded image bytes.
func (m *Memory) Get(ctx context.Context, key string, limit int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	o, ok := m.objects[key]
	if !ok {
		return nil, errors.New("object not found")
	}

	if int64(len(o.data)) > limit {
		return nil, errors.New("object exceeds limit")
	}

	return bytes.Clone(o.data), nil
}

// Put stores a copy of the supplied bytes.
func (m *Memory) Put(_ context.Context, key, _ string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.objects[key] = object{
		metadata: storage.Object{Key: key, Size: int64(len(data)), Modified: time.Now()},
		data:     bytes.Clone(data),
	}

	return nil
}

// Delete removes one object unless failure injection is enabled.
func (m *Memory) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.DeleteError != nil {
		return m.DeleteError
	}

	delete(m.objects, key)

	return nil
}

// List visits a snapshot so callbacks can query or delete objects safely.
func (m *Memory) List(_ context.Context, visit func(storage.Object) error) error {
	m.mu.Lock()

	objects := []storage.Object{}
	for _, o := range m.objects {
		objects = append(objects, o.metadata)
	}
	m.mu.Unlock()

	for _, o := range objects {
		if err := visit(o); err != nil {
			return err
		}
	}

	return nil
}

// Age sets an object's modification time for deterministic sweep tests.
func (m *Memory) Age(key string, at time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()

	o := m.objects[key]
	o.metadata.Modified = at
	m.objects[key] = o
}

// Keys lists stored keys in deterministic order.
func (m *Memory) Keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	keys := []string{}
	for key := range m.objects {
		keys = append(keys, key)
	}

	slices.Sort(keys)

	return keys
}
