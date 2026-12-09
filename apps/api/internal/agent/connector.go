package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"sort"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	githubMCPServerName    = "github-mcp-server"
	githubMCPServerVersion = "2.3.0"
	githubMCPSecretEnv     = "GITHUB_PERSONAL_ACCESS_TOKEN"
	maxMCPFrameBytes       = maxToolResultBytes
	maxMCPRunDuration      = 30 * time.Second
)

type toolConnector interface {
	Validate(context.Context) error
	Call(context.Context, string, json.RawMessage) (json.RawMessage, error)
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
	command func(context.Context) *exec.Cmd
}

func newPinnedGitHubMCP(token string) *commandConnector {
	return &commandConnector{command: func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(
			ctx,
			"github-mcp-server",
			"stdio",
			"--read-only",
			"--tools",
			"issue_read,get_file_contents",
		)
		cmd.Env = []string{githubMCPSecretEnv + "=" + token}
		cmd.Stderr = io.Discard

		return cmd
	}}
}

// fixtureConnector is used only by tests to run the official SDK over local stdio.
func fixtureConnector(command func(context.Context) *exec.Cmd) *commandConnector {
	return &commandConnector{command: command}
}

func (c *commandConnector) connect(ctx context.Context) (*mcp.ClientSession, error) {
	cmd := c.command(ctx)
	cmd.Stderr = io.Discard
	client := mcp.NewClient(&mcp.Implementation{Name: "lambda", Version: "1"}, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{},
	})

	return client.Connect(ctx, &mcp.CommandTransport{
		Command: cmd, MaxLineLength: maxMCPFrameBytes, TerminateDuration: 100 * time.Millisecond,
	}, nil)
}

func (c *commandConnector) Validate(ctx context.Context) error {
	session, err := c.connect(ctx)
	if err != nil {
		return errors.New("MCP server initialization failed")
	}
	defer func() { _ = session.Close() }()

	if session.InitializeResult().ServerInfo.Name != githubMCPServerName ||
		session.InitializeResult().ServerInfo.Version != githubMCPServerVersion {
		return errors.New("MCP server identity mismatch")
	}

	return validateConnectorTools(ctx, session)
}

func (c *commandConnector) Call(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
	if err := validateGitHubArguments(name, args); err != nil {
		return nil, err
	}

	session, err := c.connect(ctx)
	if err != nil {
		return nil, errors.New("MCP server initialization failed")
	}

	defer func() { _ = session.Close() }()

	if session.InitializeResult().ServerInfo.Name != githubMCPServerName ||
		session.InitializeResult().ServerInfo.Version != githubMCPServerVersion {
		return nil, errors.New("MCP server identity mismatch")
	}

	if err := validateConnectorTools(ctx, session); err != nil {
		return nil, err
	}

	input, err := githubArguments(name, args)
	if err != nil {
		return nil, err
	}

	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: input})
	if err != nil || result.IsError {
		return nil, errors.New("MCP tool call failed")
	}

	value := struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}{Content: make([]struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}, 0, len(result.Content))}
	for _, content := range result.Content {
		text, ok := content.(*mcp.TextContent)
		if !ok {
			return nil, errors.New("unsupported MCP result content")
		}

		value.Content = append(value.Content, struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}{"text", text.Text})
	}

	encoded, err := json.Marshal(value)
	if err != nil || len(encoded) > maxToolResultBytes {
		return nil, errors.New("MCP result exceeds limit")
	}

	return encoded, nil
}

func validateConnectorTools(ctx context.Context, session *mcp.ClientSession) error {
	var tools []*mcp.Tool

	cursor := ""
	for range 2 {
		result, err := session.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			return errors.New("MCP tool catalog unavailable")
		}

		tools = append(tools, result.Tools...)

		cursor = result.NextCursor
		if cursor == "" {
			break
		}
	}

	if cursor != "" || len(tools) != 2 {
		return errors.New("MCP tool catalog mismatch")
	}

	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })

	if tools[0].Name != "get_file_contents" || tools[1].Name != "issue_read" {
		return errors.New("MCP tool catalog mismatch")
	}

	total := 0

	for _, tool := range tools {
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil || len(schema) == 0 || len(schema) > maxSchemaBytes || validateSchema(schema) != nil ||
			!validUpstreamToolSchema(tool.Name, schema) || tool.Description == "" || len(tool.Description) > 512 ||
			len(
				tool.Meta,
			) != 0 || tool.Title != "" || tool.Annotations != nil || tool.Icons != nil || tool.OutputSchema != nil {
			return errors.New("MCP tool schema invalid")
		}

		total += len(schema) + len(tool.Name) + len(tool.Description)
	}

	if total > maxRegistryBytes {
		return errors.New("MCP tool catalog exceeds limit")
	}

	return nil
}

func validUpstreamToolSchema(name string, schema []byte) bool {
	var root map[string]json.RawMessage
	if json.Unmarshal(schema, &root) != nil || len(root) != 4 {
		return false
	}

	var (
		typeName      string
		additional    bool
		required      []string
		rawProperties map[string]json.RawMessage
	)
	if json.Unmarshal(root["type"], &typeName) != nil || typeName != "object" ||
		json.Unmarshal(root["additionalProperties"], &additional) != nil || additional ||
		json.Unmarshal(
			root["required"],
			&required,
		) != nil || json.Unmarshal(root["properties"], &rawProperties) != nil {
		return false
	}

	expected := map[string]string{"owner": "string", "repo": "string"}

	switch name {
	case "issue_read":
		expected["issue_number"] = "integer"
	case "get_file_contents":
		expected["path"], expected["ref"] = "string", "string"
	default:
		return false
	}

	if len(rawProperties) != len(expected) || len(required) != len(expected) {
		return false
	}

	for field, kind := range expected {
		var property map[string]string
		if json.Unmarshal(rawProperties[field], &property) != nil || len(property) != 1 || property["type"] != kind {
			return false
		}

		found := false
		for _, requiredField := range required {
			found = found || requiredField == field
		}

		if !found {
			return false
		}
	}

	return true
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

	var input map[string]any
	if err := json.Unmarshal(args, &input); err != nil {
		return nil, ErrInvalidRequest
	}

	input["owner"], input["repo"] = "Glioh", "lambda"
	if name == "get_file_contents" {
		input["ref"] = "ee4fdf5a0191805edbcc37a1fb17a536537f6e1b"
	}

	return input, nil
}
