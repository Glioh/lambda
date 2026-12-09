package e2b

import (
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/sandbox"
)

type fileEnvd struct {
	mu      sync.Mutex
	headers []http.Header
	writes  map[string][]byte
	entries map[string]string // path -> stat JSON entry
}

func (e *fileEnvd) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.headers = append(e.headers, r.Header.Clone())

	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/files":
		_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil {
			http.Error(w, "bad", http.StatusBadRequest)

			return
		}

		part, err := multipart.NewReader(r.Body, params["boundary"]).NextPart()
		if err != nil || part.FormName() != "file" {
			http.Error(w, "bad", http.StatusBadRequest)

			return
		}

		data, _ := io.ReadAll(part)
		if e.writes == nil {
			e.writes = map[string][]byte{}
		}

		e.writes[r.URL.Query().Get("path")] = data
		_, _ = w.Write([]byte(`[{"name":"x","type":"file","path":"` + r.URL.Query().Get("path") + `"}]`))
	case r.Method == http.MethodGet && r.URL.Path == "/files":
		data, ok := e.writes[r.URL.Query().Get("path")]
		if !ok {
			http.NotFound(w, r)

			return
		}

		_, _ = w.Write(data)
	case r.Method == http.MethodPost && r.URL.Path == "/filesystem.Filesystem/Stat":
		body, _ := io.ReadAll(r.Body)

		for path, entry := range e.entries {
			if strings.Contains(string(body), `"`+path+`"`) {
				_, _ = w.Write([]byte(`{"entry":` + entry + `}`))

				return
			}
		}

		http.Error(w, `{"code":"not_found"}`, http.StatusNotFound)
	default:
		http.NotFound(w, r)
	}
}

func TestFileTransferAgainstEnvdShape(t *testing.T) {
	envd := &fileEnvd{entries: map[string]string{
		"/home/user/output/a.txt":    `{"name":"a.txt","type":"FILE_TYPE_FILE","size":"5"}`,
		"/home/user/output/dir":      `{"name":"dir","type":"FILE_TYPE_DIRECTORY","size":"4096"}`,
		"/home/user/output/link.txt": `{"name":"link.txt","type":"FILE_TYPE_FILE","size":"9","symlinkTarget":"/etc/passwd"}`,
		"/home/user/output/s.txt":    `{"name":"s.txt","type":"FILE_TYPE_SYMLINK","size":"1"}`,
		"/home/user/output/bad.txt":  `{"name":"bad.txt","type":"FILE_TYPE_FILE","size":"nope"}`,
	}}

	server := httptest.NewServer(envd)
	t.Cleanup(server.Close)

	h := newHarness(t)
	h.adapter.envdURL = func(string, string) string { return server.URL }

	inst, err := h.adapter.Create(t.Context(), sandbox.CreateSpec{TemplateID: "tmpl_pinned", Timeout: 60e9})
	if err != nil {
		t.Fatal(err)
	}

	if err := h.adapter.WriteFile(t.Context(), inst.ID, "/home/user/input/in.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}

	envd.mu.Lock()
	wrote := string(envd.writes["/home/user/input/in.txt"])
	envd.writes["/home/user/output/a.txt"] = []byte("hello")
	hdr := envd.headers[0]
	envd.mu.Unlock()

	if wrote != "hello" || hdr.Get("X-Access-Token") != canaryEnvd {
		t.Fatalf("write = %q, token header = %q", wrote, hdr.Get("X-Access-Token"))
	}

	cases := map[string]sandbox.FileInfo{
		"/home/user/output/a.txt":    {Type: sandbox.FileRegular, Size: 5},
		"/home/user/output/dir":      {Type: sandbox.FileDirectory, Size: 4096},
		"/home/user/output/link.txt": {Type: sandbox.FileSymlink, Size: 9},
		"/home/user/output/s.txt":    {Type: sandbox.FileSymlink, Size: 1},
	}

	for path, want := range cases {
		if got, err := h.adapter.StatFile(t.Context(), inst.ID, path); err != nil || got != want {
			t.Errorf("stat %s = %+v, %v; want %+v", path, got, err, want)
		}
	}

	if _, err := h.adapter.StatFile(t.Context(), inst.ID, "/home/user/output/missing"); !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("missing err = %v", err)
	}

	if _, err := h.adapter.StatFile(t.Context(), inst.ID, "/home/user/output/bad.txt"); err == nil {
		t.Fatal("malformed size accepted")
	}

	body, err := h.adapter.OpenFile(t.Context(), inst.ID, "/home/user/output/a.txt")
	if err != nil {
		t.Fatal(err)
	}

	got, _ := io.ReadAll(body)
	_ = body.Close()

	if string(got) != "hello" {
		t.Fatalf("read = %q", got)
	}

	if _, err := h.adapter.OpenFile(t.Context(), inst.ID, "/home/user/output/none"); !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("open missing err = %v", err)
	}

	// No credential for an unknown sandbox: nothing is sent.
	if err := h.adapter.WriteFile(t.Context(), "sbx_unknown", "/home/user/input/x", nil); err == nil ||
		strings.Contains(err.Error(), canaryEnvd) {
		t.Fatalf("unknown sandbox err = %v", err)
	}
}
