package artifact_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"image"
	"image/png"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/artifact"
	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/sandboxtest"
	"github.com/Glioh/lambda/apps/api/internal/storage"
	"github.com/Glioh/lambda/apps/api/internal/storage/storagetest"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

type directory struct{}

func (directory) LinkExternalID(context.Context, string, uuid.UUID) error { return nil }

// flakyStore wraps the in-memory store with failure injection.
type flakyStore struct {
	*storagetest.Memory
	putErr    error
	corrupt   bool
	deleteErr error
	afterPut  func()
}

func (f *flakyStore) Put(ctx context.Context, key, mime string, data []byte) error {
	if f.putErr != nil {
		return f.putErr
	}

	if f.corrupt {
		data = append([]byte("X"), data...)
	}

	if err := f.Memory.Put(ctx, key, mime, data); err != nil {
		return err
	}

	if f.afterPut != nil {
		f.afterPut()
	}

	return nil
}

func (f *flakyStore) Delete(ctx context.Context, key string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}

	return f.Memory.Delete(ctx, key)
}

type fixture struct {
	pool    *pgxpool.Pool
	users   *user.Service
	chats   *chat.Service
	runs    *agent.Service
	atts    *attachment.Service
	fake    *sandboxtest.FilesFake
	store   *flakyStore
	sandbox *sandbox.Service
	svc     *artifact.Service
}

func newFixture(t *testing.T, limits artifact.Limits) *fixture {
	t.Helper()

	pool := databasetest.New(t)
	logger := slog.New(slog.DiscardHandler)
	store := &flakyStore{Memory: storagetest.New()}
	atts := attachment.NewService(pool, store, logger)
	chats := chat.NewService(pool, project.NewService(pool, atts), usage.NewService(pool), atts)
	fake := sandboxtest.NewFiles()

	sbx, err := sandbox.NewService(pool, fake, sandbox.Config{
		TemplateID: "tmpl_pinned", ConfigVersion: "e2b-restricted-v1", Env: "test",
	}, logger)
	if err != nil {
		t.Fatal(err)
	}

	svc, err := artifact.NewService(pool, sbx, atts, store, limits, logger)
	if err != nil {
		t.Fatal(err)
	}

	return &fixture{
		pool:    pool,
		users:   user.NewService(pool, directory{}, logger),
		chats:   chats,
		runs:    agent.NewService(pool, chats),
		atts:    atts,
		fake:    fake,
		store:   store,
		sandbox: sbx,
		svc:     svc,
	}
}

func (f *fixture) newUser(t *testing.T) user.User {
	t.Helper()

	u, err := f.users.Provision(t.Context(), "artifact_"+uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}

	return u
}

func pngBytes(t *testing.T) []byte {
	t.Helper()

	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}

	return b.Bytes()
}

// readyImage uploads and completes an Attachment for u.
func (f *fixture) readyImage(t *testing.T, u user.User, data []byte) uuid.UUID {
	t.Helper()

	up, err := f.atts.Request(t.Context(), u.ID, "image/png", int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}

	if err := f.store.Put(t.Context(), "u/"+u.ID.String()+"/"+up.ID.String(), "image/png", data); err != nil {
		t.Fatal(err)
	}

	if _, err := f.atts.Complete(t.Context(), u.ID, up.ID); err != nil {
		t.Fatal(err)
	}

	return up.ID
}

// newRun starts a run in a new Chat whose first Message carries the given Attachments.
func (f *fixture) newRun(t *testing.T, u user.User, attachments ...uuid.UUID) agent.Run {
	t.Helper()

	w, err := f.chats.Start(t.Context(), u, "prompt", "", attachments...)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.pool.Exec(
		t.Context(),
		`UPDATE chats SET pending_generation_id = NULL WHERE id = $1`,
		w.ChatID,
	); err != nil {
		t.Fatal(err)
	}

	run, _, err := f.runs.Start(t.Context(), u, w.ChatID, "key-"+uuid.NewString(), "mock-v1", []byte(`{"task":"x"}`))
	if err != nil {
		t.Fatal(err)
	}

	return run
}

// boxID creates the run's sandbox (lazily, as production does) and returns its provider ID.
func (f *fixture) boxID(t *testing.T, run agent.Run) string {
	t.Helper()

	if _, err := f.sandbox.Exec(t.Context(), run.ID, sandbox.ExecRequest{Command: "true"}); err != nil {
		t.Fatal(err)
	}

	alloc, err := f.sandbox.Allocation(t.Context(), run.ID)
	if err != nil {
		t.Fatal(err)
	}

	return alloc.ProviderSandboxID
}

func out(path string) []artifact.Output { return []artifact.Output{{Path: path}} }

func (f *fixture) publishOne(t *testing.T, run agent.Run, o artifact.Output) artifact.Result {
	t.Helper()

	res, err := f.svc.Publish(t.Context(), run.ID, []artifact.Output{o})
	if err != nil || len(res) != 1 {
		t.Fatalf("publish: %+v, %v", res, err)
	}

	return res[0]
}

func (f *fixture) count(t *testing.T, where string, args ...any) int {
	t.Helper()

	var n int

	if err := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM artifacts WHERE "+where, args...).
		Scan(&n); err != nil {
		t.Fatal(err)
	}

	return n
}

func (f *fixture) artifactObjects() []string {
	var keys []string

	for _, k := range f.store.Keys() {
		if strings.Contains(k, "/artifacts/") {
			keys = append(keys, k)
		}
	}

	return keys
}

func TestPublishCommitsAndOwnerReadsIt(t *testing.T) {
	f := newFixture(t, artifact.Limits{})
	u, other := f.newUser(t), f.newUser(t)
	run := f.newRun(t, u)
	box := f.boxID(t, run)

	body := []byte("name,qty\nwidget,3\n")

	f.fake.SeedDir(box, sandbox.OutputRoot)
	f.fake.SeedDir(box, sandbox.OutputRoot+"/reports")
	f.fake.Seed(box, sandbox.OutputRoot+"/reports/summary.csv", body)

	sum := sha256.Sum256(body)
	res := f.publishOne(t, run, artifact.Output{Path: "reports/summary.csv", SHA256: sum[:], ContentType: "text/csv"})

	if !res.Committed || res.Reason != "" || res.ByteSize != int64(len(body)) || res.ContentType != "text/csv" ||
		!bytes.Equal(res.SHA256, sum[:]) {
		t.Fatalf("result = %+v", res)
	}

	got, err := f.svc.Read(t.Context(), u.ID, res.ArtifactID)
	if err != nil || !bytes.Equal(got.Data, body) || got.Name != "reports/summary.csv" || got.RunID != run.ID {
		t.Fatalf("owner read = %+v, %v", got, err)
	}

	var userID, chatID uuid.UUID

	var status string
	if err := f.pool.QueryRow(
		t.Context(),
		`SELECT user_id, chat_id, status FROM artifacts WHERE id = $1`,
		res.ArtifactID,
	).Scan(&userID, &chatID, &status); err != nil ||
		userID != u.ID || status != "committed" {
		t.Fatalf("row = %v %v %q %v", userID, chatID, status, err)
	}

	list, err := f.svc.List(t.Context(), u.ID, run.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, %v", list, err)
	}

	// Another User cannot see, read or list it.
	if _, err := f.svc.Read(t.Context(), other.ID, res.ArtifactID); !errors.Is(err, artifact.ErrNotFound) {
		t.Fatalf("cross-user read err = %v", err)
	}

	if _, err := f.svc.Get(t.Context(), other.ID, res.ArtifactID); !errors.Is(err, artifact.ErrNotFound) {
		t.Fatalf("cross-user get err = %v", err)
	}

	if l, err := f.svc.List(t.Context(), other.ID, run.ID); err != nil || len(l) != 0 {
		t.Fatalf("cross-user list = %+v, %v", l, err)
	}

	// A User cannot publish from another User's run.
	if _, err := f.svc.Publish(t.Context(), uuid.New(), out("x.txt")); !errors.Is(err, artifact.ErrRunNotActive) {
		t.Fatalf("unknown run err = %v", err)
	}
}

func TestPublishRejectsUnsafePaths(t *testing.T) {
	f := newFixture(t, artifact.Limits{})
	run := f.newRun(t, f.newUser(t))
	box := f.boxID(t, run)

	secret := []byte("root:x:0:0")

	f.fake.SeedDir(box, sandbox.OutputRoot)
	f.fake.SeedDir(box, sandbox.OutputRoot+"/dir")
	f.fake.Seed(box, sandbox.OutputRoot+"/ok.txt", []byte("fine"))
	f.fake.SeedSymlink(box, sandbox.OutputRoot+"/link.txt", secret)
	f.fake.SeedSymlink(box, sandbox.OutputRoot+"/linkdir", nil)
	f.fake.Seed(box, sandbox.OutputRoot+"/linkdir/inner.txt", secret)
	f.fake.Seed(box, "/etc/passwd", secret)

	for path, want := range map[string]string{
		"../../../etc/passwd":      artifact.ReasonInvalidPath,
		"a/../ok.txt":              artifact.ReasonInvalidPath,
		"/etc/passwd":              artifact.ReasonInvalidPath,
		"%2e%2e/etc/passwd":        artifact.ReasonInvalidPath,
		"..%2fetc/passwd":          artifact.ReasonInvalidPath,
		`..\etc\passwd`:            artifact.ReasonInvalidPath,
		"./ok.txt":                 artifact.ReasonInvalidPath,
		"":                         artifact.ReasonInvalidPath,
		"ok.txt/":                  artifact.ReasonInvalidPath,
		"a\x00.txt":                artifact.ReasonInvalidPath,
		"link.txt":                 artifact.ReasonNotRegular,
		"linkdir/inner.txt":        artifact.ReasonNotRegular,
		"dir":                      artifact.ReasonNotRegular,
		"missing.txt":              artifact.ReasonNotRegular,
		strings.Repeat("a/", 20):   artifact.ReasonInvalidPath,
		strings.Repeat("a", 3000):  artifact.ReasonInvalidPath,
		"link.txt/../../etc/hosts": artifact.ReasonInvalidPath,
	} {
		res := f.publishOne(t, run, artifact.Output{Path: path})
		if res.Committed || res.Reason != want {
			t.Errorf("path %q: committed=%v reason=%q, want %q", path, res.Committed, res.Reason, want)
		}
	}

	if n := f.count(t, "true"); n != 0 || len(f.artifactObjects()) != 0 {
		t.Fatalf("rejected paths left %d rows and %v objects", n, f.artifactObjects())
	}

	if res := f.publishOne(t, run, artifact.Output{Path: "ok.txt"}); !res.Committed {
		t.Fatalf("control file rejected: %+v", res)
	}
}

func TestPublishRejectsArchivesAndWrongTypes(t *testing.T) {
	f := newFixture(t, artifact.Limits{})
	run := f.newRun(t, f.newUser(t))
	box := f.boxID(t, run)

	var gz bytes.Buffer

	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(make([]byte, 8<<20)) // a small "bomb": 8 MiB of zeros compresses to about 8 KiB
	_ = zw.Close()

	tarBlock := make([]byte, 512)
	copy(tarBlock, "file.txt")
	copy(tarBlock[257:], "ustar")

	cases := map[string][]byte{
		"bomb.txt":      gz.Bytes(),                                 // gzip bomb named as text
		"archive.zip":   {'P', 'K', 3, 4, 0, 0, 0, 0},               // zip by name and content
		"photo.png":     {'P', 'K', 3, 4, 0, 0, 0, 0},               // zip hidden behind a png name
		"report.pdf":    {0x37, 0x7a, 0xbc, 0xaf, 0x27, 0x1c, 0, 4}, // 7z behind a pdf name
		"notes.md":      tarBlock,                                   // tar behind a markdown name
		"data.json":     {0x1f, 0x8b, 8, 0},                         // gzip behind json
		"a.txt":         {'B', 'Z', 'h', '9', 0x31},                 // bzip2
		"page.html":     []byte("<script>alert(1)</script>"),        // type not on the allow-list
		"run.sh":        []byte("#!/bin/sh\nid\n"),                  // scripts are not artifacts
		"blob.bin":      {1, 2, 3, 4},                               // unknown binary
		"fake.png":      []byte("this is not a png"),                // right name, wrong content
		"bad.json":      []byte("{not json"),                        // invalid JSON
		"nul.txt":       []byte("text\x00binary"),                   // NUL in text
		"latin1.txt":    {0xe9, 0xe8, 0xe0},                         // not UTF-8
		"empty.txt":     {},                                         // empty
		"fake.pdf":      []byte("PK not a pdf"),                     // archive magic beats name
		"image.svg":     []byte("<svg onload=alert(1)/>"),           // active content
		"UPPER.ZIP.TXT": {0x28, 0xb5, 0x2f, 0xfd, 0},                // zstd
	}

	want := map[string]string{
		"bomb.txt":      artifact.ReasonArchive,
		"archive.zip":   artifact.ReasonArchive,
		"photo.png":     artifact.ReasonArchive,
		"report.pdf":    artifact.ReasonArchive,
		"notes.md":      artifact.ReasonArchive,
		"data.json":     artifact.ReasonArchive,
		"a.txt":         artifact.ReasonArchive,
		"page.html":     artifact.ReasonUnsupportedType,
		"run.sh":        artifact.ReasonUnsupportedType,
		"blob.bin":      artifact.ReasonUnsupportedType,
		"fake.png":      artifact.ReasonTypeMismatch,
		"bad.json":      artifact.ReasonTypeMismatch,
		"nul.txt":       artifact.ReasonTypeMismatch,
		"latin1.txt":    artifact.ReasonTypeMismatch,
		"empty.txt":     artifact.ReasonEmpty,
		"fake.pdf":      artifact.ReasonTypeMismatch,
		"image.svg":     artifact.ReasonUnsupportedType,
		"UPPER.ZIP.TXT": artifact.ReasonArchive,
	}

	f.fake.SeedDir(box, sandbox.OutputRoot)

	for name, data := range cases {
		f.fake.Seed(box, sandbox.OutputRoot+"/"+name, data)

		res := f.publishOne(t, run, artifact.Output{Path: name})
		if res.Committed || res.Reason != want[name] {
			t.Errorf("%s: committed=%v reason=%q, want %q", name, res.Committed, res.Reason, want[name])
		}
	}

	// A declared type that differs from the sniffed one is refused too.
	f.fake.Seed(box, sandbox.OutputRoot+"/plain.txt", []byte("hello"))

	if res := f.publishOne(
		t,
		run,
		artifact.Output{Path: "plain.txt", ContentType: "application/pdf"},
	); res.Reason != artifact.ReasonTypeMismatch {
		t.Fatalf("declared type mismatch: %+v", res)
	}

	if f.count(t, "true") != 0 || len(f.artifactObjects()) != 0 {
		t.Fatal("rejected files must leave no row and no object")
	}
}

func TestPublishCapsAreHardAndNeverTruncate(t *testing.T) {
	f := newFixture(t, artifact.Limits{MaxFileBytes: 1024, MaxFiles: 3, MaxRunBytes: 2048})
	run := f.newRun(t, f.newUser(t))
	box := f.boxID(t, run)

	f.fake.SeedDir(box, sandbox.OutputRoot)
	f.fake.Seed(box, sandbox.OutputRoot+"/big.txt", bytes.Repeat([]byte("a"), 1025))
	f.fake.Seed(box, sandbox.OutputRoot+"/edge.txt", bytes.Repeat([]byte("a"), 1024))

	if res := f.publishOne(
		t,
		run,
		artifact.Output{Path: "big.txt"},
	); res.Committed ||
		res.Reason != artifact.ReasonTooLarge {
		t.Fatalf("oversize: %+v", res)
	}

	if res := f.publishOne(t, run, artifact.Output{Path: "edge.txt"}); !res.Committed || res.ByteSize != 1024 {
		t.Fatalf("exactly at the cap: %+v", res)
	}

	// A guest that lies in stat (small) but streams more is still cut off at the cap.
	f.fake.Seed(box, sandbox.OutputRoot+"/liar.txt", []byte("tiny"))
	f.fake.Stream = func(_, path string, data []byte) io.Reader {
		if strings.HasSuffix(path, "liar.txt") {
			return io.LimitReader(zeroReader{}, 10<<20)
		}

		return bytes.NewReader(data)
	}

	if res := f.publishOne(
		t,
		run,
		artifact.Output{Path: "liar.txt"},
	); res.Committed ||
		res.Reason != artifact.ReasonTooLarge {
		t.Fatalf("lying stat: %+v", res)
	}

	f.fake.Stream = nil

	// Run total: 1024 committed, the second 1024 fits exactly, a third must not.
	f.fake.Seed(box, sandbox.OutputRoot+"/second.txt", bytes.Repeat([]byte("b"), 1024))
	f.fake.Seed(box, sandbox.OutputRoot+"/third.txt", []byte("one more byte budget"))

	if res := f.publishOne(t, run, artifact.Output{Path: "second.txt"}); !res.Committed {
		t.Fatalf("second: %+v", res)
	}

	if res := f.publishOne(
		t,
		run,
		artifact.Output{Path: "third.txt"},
	); res.Committed ||
		res.Reason != artifact.ReasonRunTooLarge {
		t.Fatalf("run total: %+v", res)
	}

	if n := f.count(t, "status = 'committed'"); n != 2 {
		t.Fatalf("committed = %d", n)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestPublishFileCountCap(t *testing.T) {
	f := newFixture(t, artifact.Limits{MaxFileBytes: 1024, MaxFiles: 2, MaxRunBytes: 4096})
	run := f.newRun(t, f.newUser(t))
	box := f.boxID(t, run)

	f.fake.SeedDir(box, sandbox.OutputRoot)

	for _, n := range []string{"1.txt", "2.txt", "3.txt"} {
		f.fake.Seed(box, sandbox.OutputRoot+"/"+n, []byte(n))
	}

	if _, err := f.svc.Publish(
		t.Context(),
		run.ID,
		[]artifact.Output{{Path: "1.txt"}, {Path: "2.txt"}, {Path: "3.txt"}},
	); !errors.Is(
		err,
		artifact.ErrInvalid,
	) {
		t.Fatalf("more declared files than the cap: %v", err)
	}

	for _, n := range []string{"1.txt", "2.txt"} {
		if res := f.publishOne(t, run, artifact.Output{Path: n}); !res.Committed {
			t.Fatalf("%s: %+v", n, res)
		}
	}

	if res := f.publishOne(
		t,
		run,
		artifact.Output{Path: "3.txt"},
	); res.Committed ||
		res.Reason != artifact.ReasonTooManyFiles {
		t.Fatalf("third file: %+v", res)
	}

	// The same path cannot be committed twice.
	if res := f.publishOne(
		t,
		run,
		artifact.Output{Path: "1.txt"},
	); res.Committed ||
		res.Reason != artifact.ReasonTooManyFiles && res.Reason != artifact.ReasonDuplicate {
		t.Fatalf("duplicate: %+v", res)
	}
}

func TestPublishChecksumMismatch(t *testing.T) {
	f := newFixture(t, artifact.Limits{})
	run := f.newRun(t, f.newUser(t))
	box := f.boxID(t, run)

	f.fake.SeedDir(box, sandbox.OutputRoot)
	f.fake.Seed(box, sandbox.OutputRoot+"/a.txt", []byte("actual bytes"))

	wrong := sha256.Sum256([]byte("expected bytes"))
	if res := f.publishOne(
		t,
		run,
		artifact.Output{Path: "a.txt", SHA256: wrong[:]},
	); res.Committed ||
		res.Reason != artifact.ReasonChecksumMismatch {
		t.Fatalf("declared digest mismatch: %+v", res)
	}

	if res := f.publishOne(t, run, artifact.Output{Path: "a.txt", SHA256: []byte("short")}); res.Committed {
		t.Fatalf("malformed digest accepted: %+v", res)
	}

	// Bytes altered between hashing and storage are caught by the post-upload verification.
	f.store.corrupt = true

	res := f.publishOne(t, run, artifact.Output{Path: "a.txt"})
	if res.Committed || res.Reason != artifact.ReasonUploadFailed {
		t.Fatalf("corrupted upload: %+v", res)
	}

	assertNoReadable(t, f, 0, "incomplete")
}

// assertNoReadable proves no committed row exists and no object remains under the artifact prefix.
func assertNoReadable(t *testing.T, f *fixture, committed int, status string) {
	t.Helper()

	if n := f.count(t, "status = 'committed'"); n != committed {
		t.Fatalf("committed rows = %d, want %d", n, committed)
	}

	if status != "" && f.count(t, "status = $1", status) == 0 {
		t.Fatalf("no %s row recorded", status)
	}

	if f.count(t, "status = 'pending'") != 0 {
		t.Fatal("a pending row was left behind")
	}

	if keys := f.artifactObjects(); len(keys) != 0 {
		t.Fatalf("objects remain: %v", keys)
	}
}

func TestUploadFailureRecordsIncompleteWithoutObject(t *testing.T) {
	f := newFixture(t, artifact.Limits{})
	u := f.newUser(t)
	run := f.newRun(t, u)
	box := f.boxID(t, run)

	f.fake.SeedDir(box, sandbox.OutputRoot)
	f.fake.Seed(box, sandbox.OutputRoot+"/a.txt", []byte("data"))

	f.store.putErr = errors.New("r2 unavailable")

	res := f.publishOne(t, run, artifact.Output{Path: "a.txt"})
	if res.Committed || res.Reason != artifact.ReasonUploadFailed || res.ArtifactID != uuid.Nil {
		t.Fatalf("result = %+v", res)
	}

	assertNoReadable(t, f, 0, "incomplete")

	if l, _ := f.svc.List(t.Context(), u.ID, run.ID); len(l) != 0 {
		t.Fatalf("incomplete artifact is listed: %+v", l)
	}

	// The failed attempt does not block a retry of the same path.
	f.store.putErr = nil

	if res := f.publishOne(t, run, artifact.Output{Path: "a.txt"}); !res.Committed {
		t.Fatalf("retry: %+v", res)
	}
}

func TestCommitFailureRecordsIncompleteAndDeletesObject(t *testing.T) {
	f := newFixture(t, artifact.Limits{})
	run := f.newRun(t, f.newUser(t))
	box := f.boxID(t, run)

	f.fake.SeedDir(box, sandbox.OutputRoot)
	f.fake.Seed(box, sandbox.OutputRoot+"/a.txt", []byte("data"))

	if _, err := f.pool.Exec(t.Context(), `
CREATE FUNCTION fail_artifact_commit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'injected commit failure'; END $$;
CREATE TRIGGER fail_commit BEFORE UPDATE ON artifacts FOR EACH ROW
WHEN (NEW.status = 'committed') EXECUTE FUNCTION fail_artifact_commit();`); err != nil {
		t.Fatal(err)
	}

	res := f.publishOne(t, run, artifact.Output{Path: "a.txt"})
	if res.Committed || res.Reason != artifact.ReasonCommitFailed {
		t.Fatalf("result = %+v", res)
	}

	assertNoReadable(t, f, 0, "incomplete")
}

// drain retries the recorded object deletions, as the object_deletions maintenance job does.
func (f *fixture) drain(t *testing.T) {
	t.Helper()

	if err := storage.NewDeletions(f.pool, f.store, storage.DeletionRetry{}, slog.New(slog.DiscardHandler)).
		Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) queued(t *testing.T) int {
	t.Helper()

	var n int
	if err := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM object_deletions").Scan(&n); err != nil {
		t.Fatal(err)
	}

	return n
}

func TestRunEndingBeforeCommitLeavesOnlyAQueuedDeletion(t *testing.T) {
	f := newFixture(t, artifact.Limits{})
	run := f.newRun(t, f.newUser(t))
	box := f.boxID(t, run)

	f.fake.SeedDir(box, sandbox.OutputRoot)
	f.fake.Seed(box, sandbox.OutputRoot+"/a.txt", []byte("data"))

	// The upload succeeds, then the run ends before the commit and the R2 delete is down.
	f.store.deleteErr = errors.New("r2 delete unavailable")
	f.store.afterPut = func() {
		_, err := f.pool.Exec(context.Background(), `UPDATE agent_runs SET status='failed', terminal_result='{}',
publication_id=gen_random_uuid() WHERE id=$1`, run.ID)
		if err != nil {
			t.Error(err)
		}
	}

	res := f.publishOne(t, run, artifact.Output{Path: "a.txt"})
	if res.Committed || res.Reason != artifact.ReasonRunEnded {
		t.Fatalf("a publication racing the run's end must not commit: %+v", res)
	}

	if f.count(t, "status = 'committed'") != 0 || f.count(t, "status = 'incomplete' AND object_key IS NULL") != 1 ||
		f.queued(t) != 1 || len(f.artifactObjects()) != 1 {
		t.Fatal("expected one incomplete row whose object awaits a recorded deletion")
	}

	f.store.deleteErr = nil
	f.drain(t)

	assertNoReadable(t, f, 0, "incomplete")

	if f.queued(t) != 0 {
		t.Fatal("deletion record remains after the object was deleted")
	}
}

func TestEndedRunCannotPublish(t *testing.T) {
	f := newFixture(t, artifact.Limits{})
	u := f.newUser(t)
	run := f.newRun(t, u)
	box := f.boxID(t, run)

	f.fake.SeedDir(box, sandbox.OutputRoot)
	f.fake.Seed(box, sandbox.OutputRoot+"/a.txt", []byte("data"))

	if _, err := f.runs.Cancel(t.Context(), u, run.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.Publish(t.Context(), run.ID, out("a.txt")); !errors.Is(err, artifact.ErrRunNotActive) {
		t.Fatalf("publish after cancel: %v", err)
	}

	if _, err := f.svc.CopyInput(t.Context(), u.ID, run.ID, uuid.New()); !errors.Is(err, artifact.ErrRunNotActive) {
		t.Fatalf("copy after cancel: %v", err)
	}
}

func TestSweepDeletesAbandonedAndOrphanedObjects(t *testing.T) {
	f := newFixture(t, artifact.Limits{})
	u := f.newUser(t)
	run := f.newRun(t, u)
	box := f.boxID(t, run)

	f.fake.SeedDir(box, sandbox.OutputRoot)
	f.fake.Seed(box, sandbox.OutputRoot+"/a.txt", []byte("data"))

	res := f.publishOne(t, run, artifact.Output{Path: "a.txt"})
	if !res.Committed {
		t.Fatalf("setup: %+v", res)
	}

	var key string
	if err := f.pool.QueryRow(t.Context(), `SELECT object_key FROM artifacts WHERE id=$1`, res.ArtifactID).
		Scan(&key); err != nil {
		t.Fatal(err)
	}

	// A crashed publication: a pending row and its object, plus an object no row references.
	orphan := "u/" + u.ID.String() + "/artifacts/" + run.ID.String() + "/" + uuid.NewString()
	_ = f.store.Memory.Put(t.Context(), orphan, "text/plain", []byte("x"))
	f.store.Age(orphan, time.Now().Add(-48*time.Hour))
	f.store.Age(key, time.Now().Add(-48*time.Hour))

	if _, err := f.pool.Exec(
		t.Context(),
		`UPDATE artifacts SET status='pending', committed_at=NULL, updated_at=now()-interval '2 hours' WHERE id=$1`,
		res.ArtifactID,
	); err != nil {
		t.Fatal(err)
	}

	if err := f.svc.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Expiry queues the abandoned object; the drain deletes it and leaves the unrecorded orphan.
	f.drain(t)

	if keys := f.artifactObjects(); len(keys) != 1 || keys[0] != orphan {
		t.Fatalf("drain left %v", keys)
	}

	if err := f.svc.SweepOrphans(t.Context()); err != nil {
		t.Fatal(err)
	}

	if keys := f.artifactObjects(); len(keys) != 0 {
		t.Fatalf("orphan sweep left %v", keys)
	}

	if _, err := f.svc.Read(t.Context(), u.ID, res.ArtifactID); !errors.Is(err, artifact.ErrNotFound) {
		t.Fatalf("abandoned artifact readable: %v", err)
	}

	if f.count(t, "status = 'incomplete' AND error_class = 'abandoned' AND object_key IS NULL") != 1 {
		t.Fatal("abandoned row not recorded as incomplete with its object cleared")
	}
}

func TestCopyInputAuthorizesFromPersistedRun(t *testing.T) {
	f := newFixture(t, artifact.Limits{})
	u, other := f.newUser(t), f.newUser(t)
	data := pngBytes(t)
	attached := f.readyImage(t, u, data)
	unattached := f.readyImage(t, u, data)
	foreign := f.readyImage(t, other, data)

	run := f.newRun(t, u, attached)
	box := f.boxID(t, run)

	if _, err := f.svc.CopyInput(t.Context(), other.ID, run.ID, attached); !errors.Is(err, artifact.ErrNotFound) {
		t.Fatalf("another user selected an input: %v", err)
	}

	path, err := f.svc.CopyInput(t.Context(), u.ID, run.ID, attached)
	if err != nil || path != sandbox.InputRoot+"/"+attached.String()+".png" {
		t.Fatalf("copy = %q, %v", path, err)
	}

	if got, ok := f.fake.Written(box, path); !ok || !bytes.Equal(got, data) {
		t.Fatal("sandbox did not receive the attachment bytes")
	}

	for name, id := range map[string]uuid.UUID{"not attached to this chat": unattached, "other user's": foreign, "unknown": uuid.New()} {
		if _, err := f.svc.CopyInput(t.Context(), u.ID, run.ID, id); !errors.Is(err, artifact.ErrNotFound) {
			t.Errorf("%s: err = %v", name, err)
		}
	}

	// An Attachment linked to a different Chat of the same User is not attachable here.
	otherRun := f.newRun(t, u, unattached)
	if _, err := f.svc.CopyInput(t.Context(), u.ID, run.ID, unattached); !errors.Is(err, artifact.ErrNotFound) {
		t.Fatalf("attachment of another chat: %v", err)
	}

	_ = otherRun

	if n := len(f.fake.Creates()); n != 1 {
		t.Fatalf("sandboxes created = %d", n)
	}
}

func TestStorageStaysPrivate(t *testing.T) {
	var _ storage.Store = (*flakyStore)(nil)

	f := newFixture(t, artifact.Limits{})
	run := f.newRun(t, f.newUser(t))
	box := f.boxID(t, run)

	f.fake.SeedDir(box, sandbox.OutputRoot)
	f.fake.Seed(box, sandbox.OutputRoot+"/a.txt", []byte("data"))

	res := f.publishOne(t, run, artifact.Output{Path: "a.txt"})
	if !res.Committed {
		t.Fatalf("%+v", res)
	}

	keys := f.artifactObjects()
	if len(keys) != 1 || strings.Contains(keys[0], "a.txt") {
		t.Fatalf("object key must be opaque: %v", keys)
	}
}

func TestPublicationWaitsForConcurrentCancellation(t *testing.T) {
	f := newFixture(t, artifact.Limits{})
	run := f.newRun(t, f.newUser(t))
	box := f.boxID(t, run)
	f.fake.SeedDir(box, sandbox.OutputRoot)
	f.fake.Seed(box, sandbox.OutputRoot+"/a.txt", []byte("data"))

	uploaded := make(chan struct{})
	proceed := make(chan struct{})
	f.store.afterPut = func() { close(uploaded); <-proceed }
	finished := make(chan []artifact.Result, 1)

	go func() {
		results, _ := f.svc.Publish(t.Context(), run.ID, out("a.txt"))
		finished <- results
	}()

	<-uploaded

	tx, err := f.pool.Begin(t.Context())
	defer func() {
		if tx != nil {
			_ = tx.Rollback(context.Background())
		}
	}()

	if err != nil {
		t.Fatal(err)
	}

	if _, err := tx.Exec(t.Context(), `UPDATE agent_runs SET status='failed', terminal_result='{}',
publication_id=gen_random_uuid() WHERE id=$1`, run.ID); err != nil {
		t.Fatal(err)
	}

	close(proceed)
	databasetest.WaitUntilBlockedBy(t, f.pool, tx)

	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	results := <-finished
	if len(results) != 1 || results[0].Committed || results[0].Reason != artifact.ReasonRunEnded {
		t.Fatalf("publication racing cancellation: %+v", results)
	}

	assertNoReadable(t, f, 0, "incomplete")
}

func TestConcurrentPublicationsRespectRunCaps(t *testing.T) {
	f := newFixture(t, artifact.Limits{MaxFileBytes: 100, MaxFiles: 2, MaxRunBytes: 150})
	run := f.newRun(t, f.newUser(t))
	box := f.boxID(t, run)
	f.fake.SeedDir(box, sandbox.OutputRoot)

	var wg sync.WaitGroup

	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt"} {
		f.fake.Seed(box, sandbox.OutputRoot+"/"+name, bytes.Repeat([]byte("x"), 75))
		wg.Go(func() {
			if _, err := f.svc.Publish(t.Context(), run.ID, out(name)); err != nil {
				t.Errorf("publish: %v", err)
			}
		})
	}

	wg.Wait()

	if n := f.count(t, "status = 'committed'"); n != 2 {
		t.Fatalf("concurrent publications committed %d files, want 2", n)
	}
}

func TestSelectedInputsRespectRunCapsAndReplay(t *testing.T) {
	f := newFixture(t, artifact.Limits{MaxFileBytes: 1024, MaxFiles: 1, MaxRunBytes: 1024})
	u := f.newUser(t)
	data := pngBytes(t)

	first, second := f.readyImage(t, u, data), f.readyImage(t, u, data)
	run := f.newRun(t, u, first, second)
	for range 2 {
		if _, err := f.svc.CopyInput(t.Context(), u.ID, run.ID, first); err != nil {
			t.Fatalf("selected input or its replay failed: %v", err)
		}
	}

	if _, err := f.svc.CopyInput(t.Context(), u.ID, run.ID, second); !errors.Is(err, artifact.ErrInvalid) {
		t.Fatalf("second distinct input exceeded count cap: %v", err)
	}
}

type failedClose struct{ io.Reader }

func (failedClose) Close() error { return errors.New("transfer cleanup unconfirmed") }

func TestPublishRejectsTransferCloseFailure(t *testing.T) {
	f := newFixture(t, artifact.Limits{})
	run := f.newRun(t, f.newUser(t))
	box := f.boxID(t, run)
	f.fake.SeedDir(box, sandbox.OutputRoot)
	f.fake.Seed(box, sandbox.OutputRoot+"/a.txt", []byte("data"))
	f.fake.Stream = func(_, _ string, data []byte) io.Reader {
		return failedClose{bytes.NewReader(data)}
	}

	result := f.publishOne(t, run, artifact.Output{Path: "a.txt"})
	if result.Committed || result.Reason != artifact.ReasonReadFailed {
		t.Fatalf("failed stream close was published: %+v", result)
	}

	assertNoReadable(t, f, 0, "")
}
