package sandboxtest

import (
	"bytes"
	"context"
	"io"
	"sync"

	"github.com/Glioh/lambda/apps/api/internal/sandbox"
)

// FilesFake is a Fake that also implements sandbox.FileProvider over an in-memory file tree.
// It does not follow symlinks, like the real adapter.
type FilesFake struct {
	*Fake

	fmu   sync.Mutex
	files map[string]map[string]entry // sandbox id -> absolute path -> entry
	// Hooks, read without locking; set before use.
	WriteErr func(id, path string) error
	// Stream replaces the body of OpenFile, e.g. to serve more bytes than Stat reported.
	Stream func(id, path string, data []byte) io.Reader
}

type entry struct {
	typ  sandbox.FileType
	data []byte
}

// NewFiles returns a FilesFake around a new Fake.
func NewFiles() *FilesFake { return &FilesFake{Fake: &Fake{}} }

func (f *FilesFake) put(id, path string, e entry) {
	f.fmu.Lock()
	defer f.fmu.Unlock()

	if f.files == nil {
		f.files = make(map[string]map[string]entry)
	}

	if f.files[id] == nil {
		f.files[id] = make(map[string]entry)
	}

	f.files[id][path] = e
}

// Seed places a regular file, as a guest process would.
func (f *FilesFake) Seed(id, path string, data []byte) {
	f.put(id, path, entry{typ: sandbox.FileRegular, data: bytes.Clone(data)})
}

// SeedDir places a directory.
func (f *FilesFake) SeedDir(id, path string) { f.put(id, path, entry{typ: sandbox.FileDirectory}) }

// SeedSymlink places a symlink; reading it through OpenFile would yield its target's bytes in a
// real sandbox, so the fake returns data to prove callers never get there.
func (f *FilesFake) SeedSymlink(id, path string, data []byte) {
	f.put(id, path, entry{typ: sandbox.FileSymlink, data: bytes.Clone(data)})
}

// Written returns the content of a file the host wrote or seeded.
func (f *FilesFake) Written(id, path string) ([]byte, bool) {
	f.fmu.Lock()
	defer f.fmu.Unlock()

	e, ok := f.files[id][path]

	return bytes.Clone(e.data), ok
}

// WriteFile implements sandbox.FileProvider.
func (f *FilesFake) WriteFile(ctx context.Context, id, path string, data []byte) error {
	if f.WriteErr != nil {
		if err := f.WriteErr(id, path); err != nil {
			return err
		}
	}

	if _, err := f.Inspect(ctx, id); err != nil {
		return err
	}

	f.Seed(id, path, data)

	return nil
}

// StatFile implements sandbox.FileProvider.
func (f *FilesFake) StatFile(_ context.Context, id, path string) (sandbox.FileInfo, error) {
	f.fmu.Lock()
	defer f.fmu.Unlock()

	e, ok := f.files[id][path]
	if !ok {
		return sandbox.FileInfo{}, &sandbox.ProviderError{Op: "stat_file", Class: "not_found", Status: 404}
	}

	return sandbox.FileInfo{Type: e.typ, Size: int64(len(e.data))}, nil
}

// OpenFile implements sandbox.FileProvider.
func (f *FilesFake) OpenFile(_ context.Context, id, path string) (io.ReadCloser, error) {
	f.fmu.Lock()
	e, ok := f.files[id][path]
	f.fmu.Unlock()

	if !ok {
		return nil, &sandbox.ProviderError{Op: "read_file", Class: "not_found", Status: 404}
	}

	if f.Stream != nil {
		stream := f.Stream(id, path, e.data)
		if body, ok := stream.(io.ReadCloser); ok {
			return body, nil
		}

		return io.NopCloser(stream), nil
	}

	return io.NopCloser(bytes.NewReader(e.data)), nil
}
