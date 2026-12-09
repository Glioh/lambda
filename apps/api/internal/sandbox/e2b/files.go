package e2b

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"

	"github.com/Glioh/lambda/apps/api/internal/sandbox"
)

// File transfer uses envd's REST /files endpoint (read and write) and the filesystem Connect
// service's unary Stat over Connect JSON. The sandbox never contacts Lambda: the host calls
// envd with the per-sandbox access token, which stays in this package.

const (
	statPath      = "/filesystem.Filesystem/Stat"
	maxStatBytes  = 64 << 10
	envdFilesUser = "user"
)

var _ sandbox.FileProvider = (*Adapter)(nil)

func (a *Adapter) fileRequest(
	ctx context.Context,
	op, id, method, path string,
	query url.Values,
	body io.Reader,
	contentType string,
) (*http.Request, error) {
	t, ok := a.target(id)
	if !ok {
		return nil, &sandbox.ProviderError{Op: op, Class: "no_credential"}
	}

	target := a.envdURL(id, t.domain) + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, &sandbox.ProviderError{Op: op, Class: "internal"}
	}

	headerInterceptor{id: id, token: t.token}.set(req.Header)

	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	return req, nil
}

// WriteFile implements sandbox.FileProvider.
func (a *Adapter) WriteFile(ctx context.Context, id, absPath string, data []byte) error {
	var buf bytes.Buffer

	mw := multipart.NewWriter(&buf)

	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="file"; filename="upload"`)
	h.Set("Content-Type", "application/octet-stream")

	part, err := mw.CreatePart(h)
	if err != nil {
		return &sandbox.ProviderError{Op: "write_file", Class: "internal"}
	}

	if _, err := part.Write(data); err != nil || mw.Close() != nil {
		return &sandbox.ProviderError{Op: "write_file", Class: "internal"}
	}

	req, err := a.fileRequest(ctx, "write_file", id, http.MethodPost, "/files",
		url.Values{"path": {absPath}, "username": {envdFilesUser}}, &buf, mw.FormDataContentType())
	if err != nil {
		return err
	}

	resp, err := a.envd.Do(req)
	if err != nil {
		return &sandbox.ProviderError{Op: "write_file", Class: transportClass(ctx)}
	}

	defer func() { _ = resp.Body.Close() }()

	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBytes))

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return &sandbox.ProviderError{Op: "write_file", Class: statusClass(resp.StatusCode), Status: resp.StatusCode}
	}

	return nil
}

type statResponse struct {
	Entry *struct {
		Type          string `json:"type"`
		Size          any    `json:"size"`
		SymlinkTarget string `json:"symlinkTarget"`
	} `json:"entry"`
}

// StatFile implements sandbox.FileProvider. envd reports symlinks as metadata instead of
// following them; a symlink target also forces the symlink type whatever the enum says.
func (a *Adapter) StatFile(ctx context.Context, id, absPath string) (sandbox.FileInfo, error) {
	payload, err := json.Marshal(map[string]string{"path": absPath})
	if err != nil {
		return sandbox.FileInfo{}, &sandbox.ProviderError{Op: "stat_file", Class: "internal"}
	}

	req, err := a.fileRequest(ctx, "stat_file", id, http.MethodPost, statPath, nil,
		bytes.NewReader(payload), "application/json")
	if err != nil {
		return sandbox.FileInfo{}, err
	}

	req.Header.Set("Connect-Protocol-Version", "1")

	resp, err := a.envd.Do(req)
	if err != nil {
		return sandbox.FileInfo{}, &sandbox.ProviderError{Op: "stat_file", Class: transportClass(ctx)}
	}

	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxStatBytes+1))
	if err != nil || len(raw) > maxStatBytes {
		return sandbox.FileInfo{}, &sandbox.ProviderError{Op: "stat_file", Class: "protocol", Status: resp.StatusCode}
	}

	if resp.StatusCode != http.StatusOK {
		return sandbox.FileInfo{}, &sandbox.ProviderError{
			Op: "stat_file", Class: statusClass(resp.StatusCode), Status: resp.StatusCode,
		}
	}

	var out statResponse
	if err := json.Unmarshal(raw, &out); err != nil || out.Entry == nil {
		return sandbox.FileInfo{}, &sandbox.ProviderError{Op: "stat_file", Class: "protocol", Status: resp.StatusCode}
	}

	info := sandbox.FileInfo{Type: sandbox.FileOther}

	switch out.Entry.Type {
	case "FILE_TYPE_FILE":
		info.Type = sandbox.FileRegular
	case "FILE_TYPE_DIRECTORY":
		info.Type = sandbox.FileDirectory
	case "FILE_TYPE_SYMLINK":
		info.Type = sandbox.FileSymlink
	}

	if out.Entry.SymlinkTarget != "" {
		info.Type = sandbox.FileSymlink
	}

	// Connect JSON encodes int64 as a string.
	switch v := out.Entry.Size.(type) {
	case string:
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return sandbox.FileInfo{}, &sandbox.ProviderError{Op: "stat_file", Class: "protocol"}
		}

		info.Size = n
	case float64:
		info.Size = int64(v)
	case nil:
	default:
		return sandbox.FileInfo{}, &sandbox.ProviderError{Op: "stat_file", Class: "protocol"}
	}

	return info, nil
}

// OpenFile implements sandbox.FileProvider. The body streams from envd; the caller enforces
// every byte limit.
func (a *Adapter) OpenFile(ctx context.Context, id, absPath string) (io.ReadCloser, error) {
	req, err := a.fileRequest(ctx, "read_file", id, http.MethodGet, "/files",
		url.Values{"path": {absPath}, "username": {envdFilesUser}}, nil, "")
	if err != nil {
		return nil, err
	}

	resp, err := a.envd.Do(req)
	if err != nil {
		return nil, &sandbox.ProviderError{Op: "read_file", Class: transportClass(ctx)}
	}

	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()

		return nil, &sandbox.ProviderError{
			Op:     "read_file",
			Class:  statusClass(resp.StatusCode),
			Status: resp.StatusCode,
		}
	}

	return resp.Body, nil
}
