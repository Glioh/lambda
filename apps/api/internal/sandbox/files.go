package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Fixed roots inside the sandbox. Callers pass paths relative to a root; nothing outside the
// roots is ever read or written through this boundary (ADR 0015, Artifact transfer path).
const (
	InputRoot  = "/home/user/input"
	OutputRoot = "/home/user/output"
)

// Limits of the transfer boundary. Policy limits (per-file, per-run, types) belong to the
// artifact owner; these only bound what one call may allocate or touch.
const (
	maxTransferBytes = 64 << 20
	maxPathBytes     = 512
	maxSegmentBytes  = 255
	maxPathDepth     = 8
)

// ErrInvalidPath rejects a path that is not a clean relative path under a transfer root.
var ErrInvalidPath = errors.New("invalid sandbox file path")

// ErrNotRegularFile means the path is missing, a symlink, a directory or another non-regular
// file, or one of its parents is a symlink or not a directory.
var ErrNotRegularFile = errors.New("sandbox path is not a regular file")

// FileType classifies a sandbox path as the provider reports it, without following links.
type FileType string

// File types.
const (
	FileRegular   FileType = "file"
	FileDirectory FileType = "directory"
	FileSymlink   FileType = "symlink"
	FileOther     FileType = "other"
)

// FileInfo is the provider's stat of one path. Providers must not follow symlinks and must
// report FileSymlink for them.
type FileInfo struct {
	Type FileType
	Size int64
}

// FileProvider is the optional file-transfer capability of a Provider. The host drives every
// transfer; the sandbox never receives a Lambda credential or a URL for Lambda storage.
// Paths are absolute and already confined by Service.
type FileProvider interface {
	// WriteFile creates or replaces one regular file with data.
	WriteFile(ctx context.Context, id, absPath string, data []byte) error
	// StatFile reports the type and size of one path without following symlinks.
	StatFile(ctx context.Context, id, absPath string) (FileInfo, error)
	// OpenFile streams one file. The caller bounds how much it reads and must Close.
	OpenFile(ctx context.Context, id, absPath string) (io.ReadCloser, error)
}

// ErrFilesUnsupported means the configured provider cannot transfer files.
var ErrFilesUnsupported = errors.New("sandbox provider does not support file transfer")

// OutputFile is a vetted regular file in the output root, ready to be streamed.
type OutputFile struct {
	// Size is the size the sandbox reported at stat time; it is not trusted for limits.
	Size int64
	Body io.ReadCloser
}

// ConfinePath validates a relative path and joins it under root. It rejects empty, absolute,
// backslash, NUL/control, percent-encoded, "." and ".." forms rather than normalizing them, so
// "a/../b" and "%2e%2e" are refused instead of resolved. The result is cleaned and lexically
// under root.
func ConfinePath(root, rel string) (string, error) {
	if rel == "" || len(rel) > maxPathBytes || !utf8.ValidString(rel) || strings.HasPrefix(rel, "/") {
		return "", ErrInvalidPath
	}

	segments := strings.Split(rel, "/")
	if len(segments) > maxPathDepth {
		return "", ErrInvalidPath
	}

	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." || len(seg) > maxSegmentBytes ||
			strings.ContainsAny(seg, "\\%") {
			return "", ErrInvalidPath
		}

		for _, r := range seg {
			if r < 0x20 || r == 0x7f || r == utf8.RuneError {
				return "", ErrInvalidPath
			}
		}
	}

	full := path.Join(root, rel)
	if !strings.HasPrefix(full, root+"/") {
		return "", ErrInvalidPath
	}

	return full, nil
}

func (s *Service) files() (FileProvider, error) {
	fp, ok := s.provider.(FileProvider)
	if !ok {
		return nil, ErrFilesUnsupported
	}

	return fp, nil
}

// WriteInput writes data to rel under InputRoot in the run's sandbox, creating the sandbox on
// first use, and returns the absolute path. The run and User come from persisted state.
func (s *Service) WriteInput(ctx context.Context, runID uuid.UUID, rel string, data []byte) (string, error) {
	abs, err := ConfinePath(InputRoot, rel)
	if err != nil {
		return "", err
	}

	if runID == uuid.Nil || len(data) > maxTransferBytes {
		return "", ErrInvalidRequest
	}

	fp, err := s.files()
	if err != nil {
		return "", err
	}

	rs := s.acquireState(runID)
	defer s.releaseState(runID, rs)

	alloc, err := s.acquire(ctx, runID, rs)
	if err != nil {
		return "", err
	}

	if !time.Now().Before(alloc.ExpiresAt) {
		return "", s.expired(ctx, runID, rs)
	}

	ctx, cancel := context.WithDeadline(ctx, minTime(alloc.ExpiresAt, time.Now().Add(30*time.Second)))
	defer cancel()

	if err := fp.WriteFile(ctx, alloc.ProviderSandboxID, abs, data); err != nil {
		return "", s.fileError(ctx, runID, rs, err)
	}

	if err := ctx.Err(); err != nil {
		return "", s.fileError(ctx, runID, rs, err)
	}

	return abs, nil
}

// OpenOutput vets rel under OutputRoot and opens it for streaming. Before reading it stats every
// parent directory and the file itself and refuses symlinks, directories and other non-regular
// files; confinement is host-side because envd only enforces the guest user's permissions. The
// guest can still change a file between the stat and the read, so callers must validate the
// bytes they receive (size cap, hash, type) and never trust the stat.
func (s *Service) OpenOutput(ctx context.Context, runID uuid.UUID, rel string) (OutputFile, error) {
	abs, err := ConfinePath(OutputRoot, rel)
	if err != nil {
		return OutputFile{}, err
	}

	if runID == uuid.Nil {
		return OutputFile{}, ErrInvalidRequest
	}

	fp, err := s.files()
	if err != nil {
		return OutputFile{}, err
	}

	rs := s.acquireState(runID)

	opened := false
	defer func() {
		if !opened {
			s.releaseState(runID, rs)
		}
	}()

	alloc, err := s.acquire(ctx, runID, rs)
	if err != nil {
		return OutputFile{}, err
	}

	if !time.Now().Before(alloc.ExpiresAt) {
		return OutputFile{}, s.expired(ctx, runID, rs)
	}

	ctx, cancel := context.WithDeadline(ctx, minTime(alloc.ExpiresAt, time.Now().Add(30*time.Second)))

	defer func() {
		if !opened {
			cancel()
		}
	}()

	id := alloc.ProviderSandboxID

	// Stat the root, each parent and the file: a symlinked parent would redirect the read.
	size, err := s.vetPath(ctx, fp, id, rel)
	if err != nil {
		return OutputFile{}, s.fileError(ctx, runID, rs, err)
	}

	body, err := fp.OpenFile(ctx, id, abs)
	if err != nil {
		return OutputFile{}, s.fileError(ctx, runID, rs, err)
	}

	opened = true

	return OutputFile{Size: size, Body: &outputBody{ReadCloser: body, readError: ctx.Err, finish: func() error {
		defer cancel()
		defer s.releaseState(runID, rs)

		if err := ctx.Err(); err != nil {
			return s.fileError(ctx, runID, rs, err)
		}

		return nil
	}}}, nil
}

type outputBody struct {
	io.ReadCloser
	once      sync.Once
	finish    func() error
	readError func() error
	err       error
}

func (b *outputBody) Read(p []byte) (int, error) {
	if err := b.readError(); err != nil {
		return 0, err
	}

	n, err := b.ReadCloser.Read(p)
	if ctxErr := b.readError(); ctxErr != nil {
		return n, ctxErr
	}

	return n, err
}

func (b *outputBody) Close() error {
	b.once.Do(func() { b.err = errors.Join(b.ReadCloser.Close(), b.finish()) })
	return b.err
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}

	return b
}

func (s *Service) fileError(ctx context.Context, runID uuid.UUID, rs *runState, err error) error {
	if ctx.Err() != nil {
		return errors.Join(ctx.Err(), s.destroy(ctx, runID, rs, EndCommandFailed))
	}

	if ErrorClass(err) == "no_credential" {
		return errors.Join(ErrSandboxLost, s.destroy(ctx, runID, rs, EndNoCredential))
	}

	return err
}

// vetPath requires the output root and every parent of rel to be a directory and rel itself to
// be a regular file, none of them symlinks, and returns the file's reported size.
func (*Service) vetPath(ctx context.Context, fp FileProvider, id, rel string) (int64, error) {
	segments := strings.Split(rel, "/")

	for i := -1; i < len(segments); i++ {
		cur := path.Join(append([]string{OutputRoot}, segments[:i+1]...)...)

		want := FileDirectory
		if i == len(segments)-1 {
			want = FileRegular
		}

		info, err := fp.StatFile(ctx, id, cur)
		if errors.Is(err, ErrNotFound) {
			return 0, ErrNotRegularFile
		}

		if err != nil {
			return 0, fmt.Errorf("sandbox output stat failed: %w", err)
		}

		if info.Type != want || info.Size < 0 {
			return 0, ErrNotRegularFile
		}

		if want == FileRegular {
			return info.Size, nil
		}
	}

	return 0, ErrNotRegularFile
}
