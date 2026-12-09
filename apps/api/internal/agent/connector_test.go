package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPFixtureServer(_ *testing.T) {
	if os.Getenv("LAMBDA_MCP_FIXTURE") == "" {
		return
	}

	protocolOut := os.Stdout
	os.Stdout = os.Stderr // Keep the Go test harness away from MCP stdout.

	mode := os.Getenv("LAMBDA_MCP_FIXTURE")
	implementation := &mcp.Implementation{Name: githubMCPServerName, Version: githubMCPServerVersion}
	if mode == "oversized-init" {
		implementation.Description = strings.Repeat("x", maxMCPFrameBytes+1)
	}

	server := mcp.NewServer(implementation, nil)
	issueSchema := json.RawMessage(
		`{"type":"object","properties":{"owner":{"type":"string"},"repo":{"type":"string"},"issue_number":{"type":"integer"}},"required":["owner","repo","issue_number"],"additionalProperties":false}`,
	)
	fileSchema := json.RawMessage(
		`{"type":"object","properties":{"owner":{"type":"string"},"repo":{"type":"string"},"path":{"type":"string"},"ref":{"type":"string"}},"required":["owner","repo","path","ref"],"additionalProperties":false}`,
	)

	if mode == "bad-catalog" {
		server.AddTool(
			&mcp.Tool{Name: "issue_write", InputSchema: json.RawMessage(`{"type":"object"}`)},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{}, nil
			},
		)
	}

	if mode == "bad-schema" {
		issueSchema = json.RawMessage(
			`{"type":"object","properties":{"owner":{"type":"string"},"repo":{"type":"string"},"issue_number":{"type":"integer"},"other":{"type":"string"}},"required":["owner","repo","issue_number","other"],"additionalProperties":false}`,
		)
	}

	if mode == "stderr-canary" {
		_, _ = io.WriteString(os.Stderr, "secret-canary-must-not-be-logged")
	}

	server.AddTool(
		&mcp.Tool{Name: "issue_read", Description: "fixture", InputSchema: issueSchema},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if mode == "hang" {
				select {}
			}

			var args map[string]any
			if json.Unmarshal(req.Params.Arguments, &args) != nil || args["owner"] != "Glioh" ||
				args["repo"] != "lambda" ||
				args["issue_number"] != float64(82) {
				return nil, fmt.Errorf("invalid issue fixture input")
			}

			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "fixture issue body"}}}, nil
		},
	)
	server.AddTool(
		&mcp.Tool{Name: "get_file_contents", Description: "fixture", InputSchema: fileSchema},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args map[string]any
			if json.Unmarshal(req.Params.Arguments, &args) != nil || args["owner"] != "Glioh" ||
				args["repo"] != "lambda" ||
				args["path"] != "README.md" ||
				args["ref"] != "ee4fdf5a0191805edbcc37a1fb17a536537f6e1b" {
				return nil, fmt.Errorf("invalid file fixture input")
			}

			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "fixture README"}}}, nil
		},
	)

	if err := server.Run(
		context.Background(),
		&mcp.IOTransport{Reader: os.Stdin, Writer: nopWriteCloser{protocolOut}, MaxLineLength: maxMCPFrameBytes},
	); err != nil {
		panic(err)
	}
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

func TestPinnedGitHubCommandUsesOnlyTheNamedSecretEnvironment(t *testing.T) {
	connector := newPinnedGitHubMCP("fixture-token-canary")

	command := connector.command(t.Context())
	if command.Path != "github-mcp-server" ||
		!reflect.DeepEqual(
			command.Args,
			[]string{"github-mcp-server", "stdio", "--read-only", "--tools", "issue_read,get_file_contents"},
		) ||
		!reflect.DeepEqual(command.Env, []string{githubMCPSecretEnv + "=fixture-token-canary"}) {
		t.Fatalf(
			"unexpected command configuration: path=%q args=%v env-names=%v",
			command.Path,
			command.Args,
			envNames(command.Env),
		)
	}
}

func envNames(values []string) []string {
	names := make([]string, 0, len(values))
	for _, value := range values {
		name, _, _ := strings.Cut(value, "=")
		names = append(names, name)
	}

	return names
}

func TestConnectorUsesBoundedOfficialStdioAndNarrowArguments(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	connector := fixtureConnector(func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, executable, "-test.run=^TestMCPFixtureServer$")
		cmd.Env = []string{"LAMBDA_MCP_FIXTURE=good"}

		return cmd
	})

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	if err := connector.Validate(ctx); err != nil {
		t.Fatal(err)
	}

	result, err := connector.Call(ctx, "issue_read", json.RawMessage(`{"issue_number":82}`))
	if err != nil || string(result) != `{"content":[{"type":"text","text":"fixture issue body"}]}` {
		t.Fatalf("result=%s err=%v", result, err)
	}

	result, err = connector.Call(ctx, "get_file_contents", json.RawMessage(`{"path":"README.md"}`))
	if err != nil || string(result) != `{"content":[{"type":"text","text":"fixture README"}]}` {
		t.Fatalf("result=%s err=%v", result, err)
	}
}

func TestConnectorRejectsUnexpectedCatalogAndArguments(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	connector := fixtureConnector(func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, executable, "-test.run=^TestMCPFixtureServer$")
		cmd.Env = []string{"LAMBDA_MCP_FIXTURE=bad-catalog"}

		return cmd
	})

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	if err := connector.Validate(ctx); err == nil {
		t.Fatal("unexpected server catalog accepted")
	}

	for _, call := range []struct {
		name string
		args string
	}{
		{"issue_read", `{"issue_number":82,"owner":"evil"}`},
		{"issue_read", `{"issue_number":83}`},
		{"get_file_contents", `{"path":"../README.md"}`},
		{"get_file_contents", `{"path":"README.md","ref":"main"}`},
		{"issue_write", `{}`},
	} {
		if err := validateGitHubArguments(call.name, []byte(call.args)); err == nil {
			t.Errorf("accepted %s %s", call.name, call.args)
		}
	}
}

func TestConnectorBoundsInitializationAndJoinsCancelledChild(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	for _, mode := range []string{"oversized-init", "bad-schema"} {
		connector := fixtureConnector(func(ctx context.Context) *exec.Cmd {
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestMCPFixtureServer$")
			cmd.Env = []string{"LAMBDA_MCP_FIXTURE=" + mode}

			return cmd
		})
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		err := connector.Validate(ctx)

		cancel()

		if err == nil {
			t.Errorf("mode %s accepted", mode)
		}
	}

	connector := fixtureConnector(func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, executable, "-test.run=^TestMCPFixtureServer$")
		cmd.Env = []string{"LAMBDA_MCP_FIXTURE=hang"}

		return cmd
	})

	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()

	started := time.Now()
	_, err = connector.Call(ctx, "issue_read", json.RawMessage(`{"issue_number":82}`))
	if err == nil || time.Since(started) > 2*time.Second {
		t.Fatalf("cancelled child duration=%s err=%v", time.Since(started), err)
	}
}
