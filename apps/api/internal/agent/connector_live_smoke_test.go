package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/ai"
)

// TestGitHubMCPLiveSmoke is the opt-in, owner-authorized live check of the pinned GitHub MCP server.
// It makes exactly one run with exactly two tool calls (issue_read 82, get_file_contents README.md)
// through the real DispatchTool boundary and prints only redacted evidence.
//
// It skips unless every one of these is set:
//
//	LAMBDA_GH_MCP_SMOKE=1
//	LAMBDA_GH_MCP_BIN         absolute path of the pinned github-mcp-server v2.3.0 binary
//	LAMBDA_GH_MCP_SHA256      lowercase hex SHA-256 of that binary
//	LAMBDA_GH_MCP_TOKEN_FILE  file holding a fine-grained token (github_pat_...), read and never logged
//	TEST_DATABASE_URL         the test PostgreSQL database
func TestGitHubMCPLiveSmoke(t *testing.T) {
	if os.Getenv("LAMBDA_GH_MCP_SMOKE") != "1" {
		t.Skip("set LAMBDA_GH_MCP_SMOKE=1 to run the live GitHub MCP smoke test")
	}

	binary, digest, tokenFile := os.Getenv("LAMBDA_GH_MCP_BIN"), os.Getenv("LAMBDA_GH_MCP_SHA256"),
		os.Getenv("LAMBDA_GH_MCP_TOKEN_FILE")
	if binary == "" || digest == "" || tokenFile == "" || os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("LAMBDA_GH_MCP_BIN, LAMBDA_GH_MCP_SHA256, LAMBDA_GH_MCP_TOKEN_FILE and TEST_DATABASE_URL are required")
	}

	if !filepath.IsAbs(binary) {
		t.Fatal("LAMBDA_GH_MCP_BIN must be an absolute path")
	}

	raw, err := os.ReadFile(tokenFile) //nolint:gosec // Operator-supplied credential file for an opt-in test.
	if err != nil {
		t.Fatal("token file unreadable")
	}

	token := strings.TrimSpace(string(raw))
	// Fail before launching anything unless the credential is a fine-grained token.
	if !strings.HasPrefix(token, "github_pat_") {
		t.Fatal("token is not a fine-grained personal access token (github_pat_ prefix required); nothing launched")
	}

	wantHeading := readmeHeadingAtPinnedCommit(t)

	f := newBoundaryFixture(t)
	target := policyTargets()[1]
	s := newPolicyScenario(t, f, target, nil)

	// The token reaches the connector only through the secrets owner, resolved for the run's owner.
	store := testSecrets(t, f.pool)
	putToken(t, store, s.owner.ID, token)

	connector, err := newPinnedGitHubMCP(store, binary, digest)
	if err != nil {
		t.Fatalf("connector configuration: %v", err)
	}

	issueCall := ai.ToolCall{ID: "smoke-issue", Name: "issue_read", Arguments: json.RawMessage(`{"issue_number":82}`)}
	fileCall := ai.ToolCall{
		ID:        "smoke-file",
		Name:      "get_file_contents",
		Arguments: json.RawMessage(`{"path":"README.md"}`),
	}
	s.committed = []ai.ToolCall{issueCall, fileCall}
	s.commit()

	f.runs.connector = connector

	// The run budget is the same 30 s ceiling run.go installs for MCP-backed runs.
	ctx, cancel := context.WithTimeout(s.ctx(), maxMCPRunDuration)
	defer cancel()

	ctx = context.WithValue(ctx, connectorBudgetKey{}, &connectorBudget{})

	started := time.Now()

	type outcome struct {
		call     ai.ToolCall
		executed ToolResult
		took     time.Duration
		text     string
	}

	var outcomes []outcome

	for _, call := range []ai.ToolCall{issueCall, fileCall} {
		callStarted := time.Now()

		result, err := f.runs.DispatchTool(ctx, s.owner, s.run.ID, s.inv, s.att, call)
		if err != nil {
			t.Fatalf("%s was not released: %v", call.Name, err)
		}

		outcomes = append(outcomes, outcome{call, result, time.Since(callStarted), releasedTextOf(t, result.Value)})
	}

	total := time.Since(started)
	if total >= maxMCPRunDuration {
		t.Fatalf("wall time %s is not under %s", total, maxMCPRunDuration)
	}

	issue, file := outcomes[0], outcomes[1]
	if !strings.Contains(issue.text, "[AH] Agent harness") {
		t.Errorf("issue 82 output does not contain its title text %q", "[AH] Agent harness")
	}

	for _, marker := range []string{`"comments":[`, `"comments": [`} {
		if strings.Contains(issue.text, marker) {
			t.Errorf("issue output contains comment content (%s)", marker)
		}
	}

	if !strings.Contains(file.text, wantHeading) {
		t.Errorf("README output does not contain the first heading line of README.md at %.7s", githubCommit)
	}

	assertNoToken(t, token, s, outcomes[0].executed.Value, outcomes[1].executed.Value)

	reserved, completed := s.states()
	if reserved != 0 || completed != 2 || strings.Count(s.logs.String(), `"outcome":"allowed"`) != 2 {
		t.Errorf("execution rows reserved=%d completed=%d, want 0/2 with two allowed audit lines", reserved, completed)
	}

	t.Logf("server=%s/%s binary_sha256=%s run=%s", githubMCPServerName, githubMCPServerVersion, digest, s.run.ID)

	for _, o := range outcomes {
		t.Logf("tool=%s execution_id=%s argument_digest=%s result_bytes=%d text_bytes=%d duration=%s",
			o.call.Name, o.executed.ExecutionID, o.executed.ArgumentDigest, len(o.executed.Value), len(o.text),
			o.took.Round(time.Millisecond))
	}

	t.Logf("total_wall_time=%s limit=%s", total.Round(time.Millisecond), maxMCPRunDuration)
}

// readmeHeadingAtPinnedCommit reads the first Markdown heading of README.md at the pinned commit
// from the local repository, so the expectation is independent of the connector under test.
func readmeHeadingAtPinnedCommit(t *testing.T) string {
	t.Helper()

	out, err := exec.CommandContext(t.Context(), "git", "show", githubCommit+":"+githubReadme).Output()
	if err != nil {
		t.Fatalf("git show %.7s:%s: %v", githubCommit, githubReadme, err)
	}

	for line := range strings.SplitSeq(string(out), "\n") {
		if line = strings.TrimRight(line, "\r"); strings.HasPrefix(line, "#") {
			return line
		}
	}

	t.Fatalf("no heading line in %.7s:%s", githubCommit, githubReadme)

	return ""
}

func releasedTextOf(t *testing.T, value json.RawMessage) string {
	t.Helper()

	var decoded struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(value, &decoded); err != nil || len(decoded.Content) == 0 {
		t.Fatalf("released value is not the normalized text shape: %v", err)
	}

	var text strings.Builder

	for _, block := range decoded.Content {
		if block.Type != "text" {
			t.Fatalf("released block type %q", block.Type)
		}

		text.WriteString(block.Text)
		text.WriteString("\n")
	}

	return text.String()
}

// assertNoToken checks every sink the test can reach: audit logs, stored execution rows and the
// released values. Errors never embed the token (connector errors are fixed strings).
func assertNoToken(t *testing.T, token string, s *policyScenario, released ...json.RawMessage) {
	t.Helper()

	if strings.Contains(s.logs.String(), token) {
		t.Error("captured logs contain the token")
	}

	var rows string
	if err := s.f.pool.QueryRow(t.Context(), `SELECT coalesce(string_agg(e::text, ' '), '')
		FROM agent_tool_executions e WHERE e.run_id = $1`, s.run.ID).Scan(&rows); err != nil {
		t.Fatal("stored execution rows unreadable")
	}

	if strings.Contains(rows, token) || strings.Contains(s.storedResults(), token) {
		t.Error("stored execution rows contain the token")
	}

	for _, value := range released {
		if strings.Contains(string(value), token) {
			t.Error("a released result contains the token")
		}
	}
}

// TestGitHubMCPBinaryIdentityAndCatalog launches the pinned binary with a placeholder token and runs only
// the adapter's identity and catalog validation (initialize and tools/list; no tool call, no credential).
// It skips unless LAMBDA_GH_MCP_BIN, LAMBDA_GH_MCP_SHA256 and TEST_DATABASE_URL are set.
func TestGitHubMCPBinaryIdentityAndCatalog(t *testing.T) {
	binary, digest := os.Getenv("LAMBDA_GH_MCP_BIN"), os.Getenv("LAMBDA_GH_MCP_SHA256")
	if binary == "" || digest == "" || os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip(
			"set LAMBDA_GH_MCP_BIN, LAMBDA_GH_MCP_SHA256 and TEST_DATABASE_URL to validate the pinned binary offline",
		)
	}

	f := newBoundaryFixture(t)
	store := testSecrets(t, f.pool)
	owner, run, _, _, _ := f.start(t, "identity-check")
	putToken(t, store, owner.ID, "placeholder-token-not-a-credential")

	connector, err := newPinnedGitHubMCP(store, binary, digest)
	if err != nil {
		t.Fatalf("connector configuration: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	if err := connector.Validate(ctx, runScope{userID: owner.ID, runID: run.ID}); err != nil {
		t.Fatalf("pinned binary failed identity/catalog validation: %v", err)
	}
}
