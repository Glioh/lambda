package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Glioh/lambda/apps/api/internal/secrets"
)

const (
	githubMCPServerName = "github-mcp-server"
	// githubMCPServerVersion is the exact string the pinned release reports in initialize (with the "v").
	githubMCPServerVersion = "v2.3.0"
	githubMCPSecretEnv     = "GITHUB_PERSONAL_ACCESS_TOKEN"
	maxMCPFrameBytes       = maxToolResultBytes
	maxMCPRunDuration      = 30 * time.Second
	maxMCPExecutableBytes  = 256 << 20

	githubOwner  = "Glioh"
	githubRepo   = "lambda"
	githubIssue  = 82
	githubCommit = "ee4fdf5a0191805edbcc37a1fb17a536537f6e1b"
	githubReadme = "README.md"
	// githubReadmeURI is the resource URI the pinned server reports for README.md at githubCommit.
	githubReadmeURI = "repo://" + githubOwner + "/" + githubRepo + "/sha/" + githubCommit + "/contents/" + githubReadme
)

// pinnedGitHubToolDigests are SHA-256 digests of the canonical JSON (encoding/json of mcp.Tool, which sorts
// map keys) of every tool object that github-mcp-server v2.3.0 (commit c6b62954) advertises when launched
// as `stdio --read-only --tools issue_read,get_file_contents`. The capture is committed as
// testdata/github-mcp-v2.3.0-tools.json; a test recomputes these digests from it. Any difference in any
// field (description, schemas, annotations, icons, title, _meta), or an extra or missing tool, fails closed.
// The model never sees these upstream schemas; it sees only the narrowed registry descriptors.
func pinnedGitHubToolDigests() map[string]string {
	return map[string]string{
		"get_file_contents": "b45905821f87d763cba183bde23340ba714bce71ddc29af712979ab6c00c3ce6",
		"issue_read":        "8c9944abccb6e03542e8f3ccec91752f5be7c14256e69e45879242939109dea4",
	}
}

// toolConnector receives the persisted run scope so it can resolve the owning User's credential;
// nothing model-supplied reaches it except the validated tool arguments.
type toolConnector interface {
	Validate(context.Context, runScope) error
	Call(context.Context, runScope, string, json.RawMessage) (json.RawMessage, error)
}

// credentialResolver is the trusted secrets owner (*secrets.Service in production).
type credentialResolver interface {
	Resolve(context.Context, secrets.Grant) (secrets.Value, error)
}

type connectorBudgetKey struct{}

type connectorBudget struct {
	mu      sync.Mutex
	elapsed time.Duration
}

func beginConnectorBudget(ctx context.Context, limit time.Duration) (time.Duration, func()) {
	budget, ok := ctx.Value(connectorBudgetKey{}).(*connectorBudget)
	if !ok {
		return limit, func() {}
	}

	budget.mu.Lock()
	remaining := maxMCPRunDuration - budget.elapsed
	budget.mu.Unlock()

	if remaining < limit {
		limit = remaining
	}

	started := time.Now()

	return limit, func() {
		budget.mu.Lock()
		budget.elapsed += time.Since(started)
		budget.mu.Unlock()
	}
}

type commandConnector struct {
	command func(context.Context) (*exec.Cmd, error)
	// credentials resolves the GitHub token per launch. It is nil only for test fixtures that
	// set their own child environment.
	credentials credentialResolver
}

// newPinnedGitHubMCP builds the connector for the pinned GitHub MCP server binary.
//
// executable must be an absolute path from trusted configuration (never a PATH lookup) and
// expectedSHA256 the lowercase hex digest of the reviewed build. The file is hashed before every
// launch and the launch is refused on a mismatch. This narrows but does not close a TOCTOU window:
// a writer that can replace the file between the hash and the exec wins, so the executable and its
// directory must be writable only by the trusted operator. The token is resolved through
// credentials for the run's owning User on every launch, after the digest check; the child
// environment is exactly the named secret. On Windows os/exec appends SYSTEMROOT itself, which is
// all the Go runtime needs.
func newPinnedGitHubMCP(credentials credentialResolver, executable, expectedSHA256 string) (*commandConnector, error) {
	digest, err := hex.DecodeString(expectedSHA256)
	if credentials == nil || err != nil || len(digest) != sha256.Size ||
		strings.ToLower(expectedSHA256) != expectedSHA256 ||
		!filepath.IsAbs(executable) || filepath.Clean(executable) != executable {
		return nil, errors.New("invalid GitHub MCP connector configuration")
	}

	return &commandConnector{command: func(ctx context.Context) (*exec.Cmd, error) {
		if err := verifyExecutableDigest(executable, expectedSHA256); err != nil {
			return nil, err
		}

		//nolint:gosec // The path is trusted configuration and its digest was verified just above.
		cmd := exec.CommandContext(ctx, executable, "stdio", "--read-only", "--tools", "issue_read,get_file_contents")
		cmd.Env = []string{}

		return cmd, nil
	}, credentials: credentials}, nil
}

func verifyExecutableDigest(path, expected string) error {
	file, err := os.Open(path) //nolint:gosec // Trusted absolute path from configuration.
	if err != nil {
		return errors.New("MCP server executable unavailable")
	}

	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxMCPExecutableBytes {
		return errors.New("MCP server executable unavailable")
	}

	hash := sha256.New()
	if _, err := io.Copy(hash, io.LimitReader(file, maxMCPExecutableBytes+1)); err != nil {
		return errors.New("MCP server executable unavailable")
	}

	if hex.EncodeToString(hash.Sum(nil)) != expected {
		return errors.New("MCP server executable digest mismatch")
	}

	return nil
}

// fixtureConnector is used only by tests to run the official SDK over local stdio.
func fixtureConnector(command func(context.Context) *exec.Cmd) *commandConnector {
	return &commandConnector{command: func(ctx context.Context) (*exec.Cmd, error) { return command(ctx), nil }}
}

// launch builds the child command and, for a credentialed connector, adds the token resolved for
// the persisted run. The grant comes only from scope (persisted run state) and this connector's
// fixed purpose. Resolution errors are fixed strings, so neither the token nor its state leaks.
func (c *commandConnector) launch(ctx context.Context, scope runScope) (*exec.Cmd, error) {
	cmd, err := c.command(ctx)
	if err != nil || c.credentials == nil {
		return cmd, err
	}

	token, err := c.credentials.Resolve(ctx, secrets.Grant{
		UserID: scope.userID, RunID: scope.runID, Purpose: secrets.PurposeGitHubMCP,
	})
	if err != nil {
		return nil, errors.New("MCP connector credential unavailable")
	}

	cmd.Env = append(cmd.Env, githubMCPSecretEnv+"="+token.Reveal())
	token.Destroy()

	return cmd, nil
}

func (c *commandConnector) connect(ctx context.Context, scope runScope) (*mcp.ClientSession, error) {
	cmd, err := c.launch(ctx, scope)
	if err != nil {
		return nil, err
	}

	cmd.Stderr = io.Discard
	client := mcp.NewClient(&mcp.Implementation{Name: "lambda", Version: "1"}, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{},
	})

	return client.Connect(ctx, &mcp.CommandTransport{
		Command: cmd, MaxLineLength: maxMCPFrameBytes, TerminateDuration: 100 * time.Millisecond,
	}, nil)
}

func (c *commandConnector) Validate(ctx context.Context, scope runScope) error {
	session, err := c.connect(ctx, scope)
	if err != nil {
		return errors.New("MCP server initialization failed")
	}
	defer func() { _ = session.Close() }()

	return validateConnectorSession(ctx, session)
}

func validateConnectorSession(ctx context.Context, session *mcp.ClientSession) error {
	info := session.InitializeResult().ServerInfo
	if info == nil || info.Name != githubMCPServerName || info.Version != githubMCPServerVersion {
		return errors.New("MCP server identity mismatch")
	}

	return validateConnectorTools(ctx, session)
}

func (c *commandConnector) Call(
	ctx context.Context,
	scope runScope,
	name string,
	args json.RawMessage,
) (json.RawMessage, error) {
	if err := validateGitHubArguments(name, args); err != nil {
		return nil, err
	}

	input, err := githubArguments(name, args)
	if err != nil {
		return nil, err
	}

	session, err := c.connect(ctx, scope)
	if err != nil {
		return nil, errors.New("MCP server initialization failed")
	}

	defer func() { _ = session.Close() }()

	if err := validateConnectorSession(ctx, session); err != nil {
		return nil, err
	}

	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: input})
	if err != nil || result.IsError {
		return nil, errors.New("MCP tool call failed")
	}

	return normalizeGitHubResult(name, result)
}

type releasedText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// normalizeGitHubResult releases only text. A text resource is accepted solely for README.md at the
// pinned commit. StructuredContent and _meta are never released.
func normalizeGitHubResult(name string, result *mcp.CallToolResult) (json.RawMessage, error) {
	value := struct {
		Content []releasedText `json:"content"`
	}{Content: make([]releasedText, 0, len(result.Content))}

	total := 0

	for _, content := range result.Content {
		var text string

		switch block := content.(type) {
		case *mcp.TextContent:
			text = block.Text
		case *mcp.EmbeddedResource:
			if name != "get_file_contents" || block.Resource == nil || block.Resource.URI != githubReadmeURI ||
				len(block.Resource.Blob) != 0 {
				return nil, errors.New("unsupported MCP result content")
			}

			text = block.Resource.Text
		default:
			return nil, errors.New("unsupported MCP result content")
		}

		if !utf8Text(text) {
			return nil, errors.New("invalid MCP result text")
		}

		if total += len(text); total > maxToolResultBytes {
			return nil, errors.New("MCP result exceeds limit")
		}

		value.Content = append(value.Content, releasedText{"text", text})
	}

	if len(value.Content) == 0 {
		return nil, errors.New("empty MCP result")
	}

	encoded, err := json.Marshal(value)
	if err != nil || len(encoded) > maxToolResultBytes {
		return nil, errors.New("MCP result exceeds limit")
	}

	return encoded, nil
}

// canonicalToolDigest hashes the whole tool object as the SDK decodes it. Fields the SDK model does
// not know are dropped before hashing; the binary digest pin is what covers those.
func canonicalToolDigest(tool *mcp.Tool) (string, error) {
	encoded, err := json.Marshal(tool)
	if err != nil {
		return "", err
	}

	digest := sha256.Sum256(encoded)

	return hex.EncodeToString(digest[:]), nil
}

func validateConnectorTools(ctx context.Context, session *mcp.ClientSession) error {
	result, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		return errors.New("MCP tool catalog unavailable")
	}

	digests := pinnedGitHubToolDigests()
	if result.NextCursor != "" || len(result.Tools) != len(digests) {
		return errors.New("MCP tool catalog mismatch")
	}

	seen := make(map[string]bool, len(result.Tools))

	for _, tool := range result.Tools {
		want, ok := digests[tool.Name]
		if !ok || seen[tool.Name] {
			return errors.New("MCP tool catalog mismatch")
		}

		seen[tool.Name] = true

		got, err := canonicalToolDigest(tool)
		if err != nil || got != want {
			return errors.New("MCP tool catalog mismatch")
		}
	}

	return nil
}

func validateGitHubArguments(name string, args []byte) error {
	if len(args) == 0 {
		return ErrInvalidRequest
	}

	fields, err := decodeGitHubFields(args)
	if err != nil {
		return err
	}

	switch name {
	case "issue_read":
		var number int
		if len(fields) != 1 || json.Unmarshal(fields["issue_number"], &number) != nil || number != 82 {
			return ErrInvalidRequest
		}
	case "get_file_contents":
		var path string
		if len(fields) != 1 || json.Unmarshal(fields["path"], &path) != nil || path != "README.md" {
			return ErrInvalidRequest
		}
	default:
		return ErrInvalidRequest
	}

	return nil
}

func decodeGitHubFields(args []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(args))

	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, ErrInvalidRequest
	}

	fields := make(map[string]json.RawMessage, 1)

	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, ErrInvalidRequest
		}

		fieldName, ok := key.(string)
		if !ok || fields[fieldName] != nil {
			return nil, ErrInvalidRequest
		}

		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return nil, ErrInvalidRequest
		}

		fields[fieldName] = value
	}

	if token, err = decoder.Token(); err != nil || token != json.Delim('}') || decoder.Decode(new(any)) != io.EOF {
		return nil, ErrInvalidRequest
	}

	return fields, nil
}

func githubArguments(name string, args json.RawMessage) (map[string]any, error) {
	if err := validateGitHubArguments(name, args); err != nil {
		return nil, err
	}

	// Every upstream argument is host-derived. validateGitHubArguments already proved the model
	// supplied nothing but the one fixed value, so nothing from args is forwarded: no method, ref,
	// sha, fields, or pagination can come from the model.
	switch name {
	case "issue_read":
		return map[string]any{
			"method": "get", "owner": githubOwner, "repo": githubRepo, "issue_number": githubIssue,
		}, nil
	case "get_file_contents":
		return map[string]any{
			"owner": githubOwner, "repo": githubRepo, "path": githubReadme, "sha": githubCommit,
		}, nil
	}

	return nil, ErrInvalidRequest
}
