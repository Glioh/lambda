package agent

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/agent/internal/agentdb"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

const (
	maxRegistryBytes = 16 << 10
	maxSchemaBytes   = 8 << 10
	maxSchemaDepth   = 8
	maxDiscoveryPage = 10
)

type toolDescriptor struct {
	Name           string          `json:"name"`
	Version        string          `json:"version"`
	Description    string          `json:"description"`
	InputSchema    json.RawMessage `json:"input_schema"`
	OutputContract string          `json:"output_contract"`
	SchemaDigest   string          `json:"schema_digest"`
	Backend        string          `json:"backend"`
	Capability     string          `json:"capability"`
	Effect         string          `json:"effect"`
	RetryClass     string          `json:"retry_class"`
	TimeoutMillis  int             `json:"timeout_ms"`
	MaxInputBytes  int             `json:"max_input_bytes"`
	MaxOutputBytes int             `json:"max_output_bytes"`
}

type toolPage struct {
	Tools      []toolDescriptor `json:"tools"`
	NextCursor string           `json:"next_cursor,omitempty"`
}

const (
	mockToolSchema = `{"type":"object","properties":{"key":{"type":"string","enum":["alpha","beta"]}},"required":["key"],"additionalProperties":false}`
	issueSchema    = `{"type":"object","properties":{"issue_number":{"type":"integer","enum":[82]}},"required":["issue_number"],"additionalProperties":false}`
	fileSchema     = `{"type":"object","properties":{"path":{"type":"string","enum":["README.md"]}},"required":["path"],"additionalProperties":false}`
)

// fixedToolCatalog contains narrowed model metadata; dispatch revalidates every call.
func fixedToolCatalog() []toolDescriptor {
	catalog := []toolDescriptor{
		{
			Name: mockToolName, Version: "1", Description: mockToolDescription,
			InputSchema: json.RawMessage(mockToolSchema), OutputContract: "Run-scoped mock resource JSON.",
			Backend: "native_mock", Capability: "mock.read", Effect: "read", RetryClass: "safe_read",
			TimeoutMillis: 1000, MaxInputBytes: maxToolArgsBytes, MaxOutputBytes: maxToolResultBytes,
		},
		{
			Name: "issue_read", Version: "1", Description: "Read one issue from the fixed Glioh/lambda repository.",
			InputSchema: json.RawMessage(issueSchema), OutputContract: "Issue metadata and body; no comments.",
			Backend: "mcp_stdio", Capability: "github.issue.read", Effect: "read", RetryClass: "no_retry",
			TimeoutMillis: 10_000, MaxInputBytes: 8 << 10, MaxOutputBytes: maxToolResultBytes,
		},
		{
			Name:           "get_file_contents",
			Version:        "1",
			Description:    "Read an allowed file from the fixed Glioh/lambda repository.",
			InputSchema:    json.RawMessage(fileSchema),
			OutputContract: "Contents of an allowed repository file.",
			Backend:        "mcp_stdio",
			Capability:     "github.contents.read",
			Effect:         "read",
			RetryClass:     "no_retry",
			TimeoutMillis:  10_000,
			MaxInputBytes:  8 << 10,
			MaxOutputBytes: maxToolResultBytes,
		},
	}

	for i := range catalog {
		catalog[i].SchemaDigest = schemaDigest(catalog[i].InputSchema)
	}

	return catalog
}

func schemaDigest(schema []byte) string {
	digest := sha256.Sum256(schema)
	return hex.EncodeToString(digest[:])
}

func validateCatalog(catalog []toolDescriptor) error {
	if len(catalog) > 2*maxDiscoveryPage {
		return ErrInvalidRequest
	}

	seen := make(map[string]bool, len(catalog))
	total := 0

	for _, tool := range catalog {
		if !validToolName(tool.Name) || tool.Version != "1" || tool.Description == "" ||
			tool.OutputContract == "" || tool.TimeoutMillis < 1 || tool.TimeoutMillis > 30_000 ||
			tool.MaxInputBytes < 1 || tool.MaxInputBytes > maxToolArgsBytes ||
			tool.MaxOutputBytes < 1 || tool.MaxOutputBytes > maxEventPayload || seen[tool.Name] {
			return ErrInvalidRequest
		}

		seen[tool.Name] = true
		if !validBackend(tool.Backend) || tool.Capability == "" ||
			tool.Effect != "read" && tool.Effect != "sandbox_local" &&
				tool.Effect != "external_write" && tool.Effect != "sensitive_or_irreversible" ||
			tool.RetryClass != "safe_read" && tool.RetryClass != "no_retry" && tool.RetryClass != "idempotent" {
			return ErrInvalidRequest
		}

		if len(tool.InputSchema) == 0 || len(tool.InputSchema) > maxSchemaBytes ||
			tool.SchemaDigest != schemaDigest(tool.InputSchema) || validateSchema(tool.InputSchema) != nil {
			return ErrInvalidRequest
		}

		total += len(tool.Name) + len(tool.Version) + len(tool.Description) + len(tool.InputSchema) +
			len(tool.OutputContract) + len(tool.SchemaDigest) + len(tool.Backend) +
			len(tool.Capability) + len(tool.Effect) + len(tool.RetryClass) + 32
		if total > maxRegistryBytes {
			return ErrInvalidRequest
		}
	}

	encoded, err := json.Marshal(catalog)
	if err != nil || len(encoded) > maxRegistryBytes {
		return ErrInvalidRequest
	}

	return nil
}

func validToolName(name string) bool {
	if name == "" || len(name) > 128 || strings.TrimSpace(name) != name {
		return false
	}

	for _, ch := range name {
		if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') && ch != '.' && ch != '_' && ch != '-' {
			return false
		}
	}

	return true
}

func validBackend(backend string) bool {
	return backend == "native_mock" || backend == "mcp_stdio" || backend == "e2b_code" || backend == "native_fixture" ||
		backend == "native_context" || backend == "native_public_fixture" || backend == "native_write"
}

// validateSchema accepts a small JSON Schema subset as metadata; it does not validate tool inputs.
func validateSchema(schema []byte) error {
	decoder := json.NewDecoder(strings.NewReader(string(schema)))

	var value any
	if err := decoder.Decode(&value); err != nil {
		return err
	}

	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("multiple schema values")
	}

	if schemaDepth(value, 1) > maxSchemaDepth {
		return errors.New("schema too deep")
	}

	return validateSchemaNode(value, true)
}

func validateSchemaNode(value any, root bool) error {
	node, ok := value.(map[string]any)
	if !ok {
		return errors.New("schema node must be an object")
	}

	typeName, ok := node["type"].(string)
	if !ok || root && typeName != "object" ||
		!root && typeName != "object" && typeName != "string" && typeName != "integer" {
		return errors.New("unsupported schema type")
	}

	for key := range node {
		if key != "type" && key != "properties" && key != "required" && key != "additionalProperties" &&
			key != "enum" && key != "minimum" {
			return errors.New("unsupported schema keyword")
		}
	}

	return errors.Join(
		validateProperties(node, typeName),
		validateRequired(node, typeName),
		validateAdditionalProperties(node, typeName),
		validateEnum(node),
		validateMinimum(node, typeName),
	)
}

func validateProperties(node map[string]any, typeName string) error {
	properties, exists := node["properties"]
	if !exists {
		return nil
	}

	propertyMap, ok := properties.(map[string]any)
	if !ok || typeName != "object" {
		return errors.New("invalid properties")
	}

	for _, property := range propertyMap {
		if err := validateSchemaNode(property, false); err != nil {
			return err
		}
	}

	return nil
}

func validateRequired(node map[string]any, typeName string) error {
	required, exists := node["required"]
	if !exists {
		return nil
	}

	requiredNames, ok := required.([]any)
	properties, _ := node["properties"].(map[string]any)

	if !ok || typeName != "object" {
		return errors.New("invalid required")
	}

	for _, name := range requiredNames {
		key, ok := name.(string)
		if !ok || properties[key] == nil {
			return errors.New("required property is missing")
		}
	}

	return nil
}

func validateAdditionalProperties(node map[string]any, typeName string) error {
	extra, exists := node["additionalProperties"]
	if !exists {
		return nil
	}

	if _, ok := extra.(bool); !ok || typeName != "object" {
		return errors.New("invalid additionalProperties")
	}

	return nil
}

func validateEnum(node map[string]any) error {
	enum, exists := node["enum"]
	if !exists {
		return nil
	}

	if _, ok := enum.([]any); !ok {
		return errors.New("invalid enum")
	}

	return nil
}

func validateMinimum(node map[string]any, typeName string) error {
	minimum, exists := node["minimum"]
	if !exists {
		return nil
	}

	if _, ok := minimum.(float64); !ok || typeName != "integer" {
		return errors.New("invalid minimum")
	}

	return nil
}

func schemaDepth(value any, depth int) int {
	deepest := depth

	switch node := value.(type) {
	case map[string]any:
		for _, child := range node {
			if next := schemaDepth(child, depth+1); next > deepest {
				deepest = next
			}
		}
	case []any:
		for _, child := range node {
			if next := schemaDepth(child, depth+1); next > deepest {
				deepest = next
			}
		}
	}

	return deepest
}

//nolint:gocognit // Keep configuration-specific capability allowlists together.
func authorizedCatalog(catalog []toolDescriptor, configVersion string) []toolDescriptor {
	var allowed []toolDescriptor

	for _, tool := range catalog {
		if configVersion == publicEvaluationConfig && (tool.Name == publicReadTool || tool.Name == "codemode") &&
			authorizedToolDescriptor(tool, 0) {
			allowed = append(allowed, cloneTool(tool))
		}

		if (configVersion == "mock-v1" || configVersion == evaluationConfig) && tool.Backend == "native_context" &&
			authorizedToolDescriptor(tool, 0) {
			allowed = append(allowed, cloneTool(tool))
		}

		if configVersion == evaluationConfig &&
			(tool.Name == "codemode" && tool.Backend == "e2b_code" || tool.Name == recordsToolName && tool.Backend == "native_fixture") &&
			authorizedToolDescriptor(tool, 0) {
			allowed = append(allowed, cloneTool(tool))
		}

		if configVersion == "mock-v1" && tool.Name == "codemode" && tool.Backend == "e2b_code" &&
			tool.Capability == "code.execute" &&
			tool.Effect == "sandbox_local" {
			allowed = append(allowed, tool)
		}

		if configVersion == WriteConfig && (tool.Name == writeToolName && authorizedWriteDescriptor(tool, 0) ||
			tool.Name == mockToolName && authorizedMockDescriptor(tool, 0)) {
			allowed = append(allowed, cloneTool(tool))
		}

		if configVersion == "mock-v1" && tool.Name == mockToolName && tool.Version == "1" &&
			tool.Backend == "native_mock" && tool.Capability == "mock.read" && tool.Effect == "read" {
			allowed = append(allowed, cloneTool(tool))
		}

		if configVersion == "github-mcp-v1" && (tool.Name == "issue_read" || tool.Name == "get_file_contents") &&
			tool.Version == "1" && tool.Backend == "mcp_stdio" && tool.Effect == "read" {
			allowed = append(allowed, cloneTool(tool))
		}
	}

	return allowed
}

func cloneTool(tool toolDescriptor) toolDescriptor {
	tool.InputSchema = append(json.RawMessage(nil), tool.InputSchema...)
	return tool
}

func discoverPage(catalog []toolDescriptor, runID, cursor string, limit int) (toolPage, error) {
	if limit < 1 || limit > maxDiscoveryPage {
		return toolPage{}, ErrInvalidRequest
	}

	if len(catalog) > 2*limit {
		return toolPage{}, ErrInvalidRequest
	}

	start, pageNum := 0, 1

	if cursor != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil {
			return toolPage{}, ErrInvalidRequest
		}

		parts := strings.Split(string(decoded), ":")
		if len(parts) != 3 || parts[0] != runID {
			return toolPage{}, ErrInvalidRequest
		}

		var parseErr error

		start, parseErr = strconv.Atoi(parts[1])
		if parseErr != nil || start < 1 || start > maxDiscoveryPage || parts[2] != "2" {
			return toolPage{}, ErrInvalidRequest
		}

		pageNum = 2
	}

	if start+limit > 2*maxDiscoveryPage {
		return toolPage{}, ErrInvalidRequest
	}

	if start >= len(catalog) {
		return toolPage{}, nil
	}

	end := min(start+limit, len(catalog))

	page := toolPage{Tools: make([]toolDescriptor, 0, end-start)}
	for _, tool := range catalog[start:end] {
		page.Tools = append(page.Tools, cloneTool(tool))
	}

	if end < len(catalog) && pageNum == 1 {
		page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%s:%d:2", runID, end)))
	}

	return page, nil
}

// DiscoverTools authorizes the persisted User/run/generation before exposing schemas.
func (s *Service) DiscoverTools(
	ctx context.Context,
	u user.User,
	runID uuid.UUID,
	cursor string,
	limit int,
) (toolPage, error) {
	catalog := s.toolCatalog()

	if u.ID == uuid.Nil || runID == uuid.Nil || limit < 1 || limit > maxDiscoveryPage ||
		validateCatalog(catalog) != nil {
		return toolPage{}, ErrInvalidRequest
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return toolPage{}, err
	}

	defer func() { _ = tx.Rollback(ctx) }()

	r, err := s.q.WithTx(tx).GetAgentRun(ctx, agentdb.GetAgentRunParams{ID: runID, UserID: u.ID})
	if err != nil {
		return toolPage{}, runLookupError(err)
	}

	run := fromDB(r)

	current, err := s.chats.LockAgentPublicationTx(ctx, tx, u.ID, run.ChatID)
	if err != nil {
		return toolPage{}, err
	}

	r, err = s.q.WithTx(tx).GetAgentRunForUpdate(ctx, agentdb.GetAgentRunForUpdateParams{ID: runID, UserID: u.ID})
	if err != nil {
		return toolPage{}, runLookupError(err)
	}

	run = fromDB(r)
	if run.Status != "running" || current != run.GenerationID {
		return toolPage{}, ErrRunTerminal
	}

	if !s.enabledConfig(run.ConfigVersion) && (run.ConfigVersion != "github-mcp-v1" || s.connector == nil) {
		return toolPage{}, ErrInvalidRequest
	}

	if err := tx.Commit(ctx); err != nil {
		return toolPage{}, err
	}

	if run.ConfigVersion == "github-mcp-v1" {
		timeout, finishBudget := beginConnectorBudget(ctx, 10*time.Second)
		defer finishBudget()

		if timeout <= 0 {
			return toolPage{}, context.DeadlineExceeded
		}

		scope := runScope{
			userID: run.UserID, workspaceID: run.ProjectWorkspaceID, chatID: run.ChatID,
			runID: run.ID, generationID: run.GenerationID, configVersion: run.ConfigVersion,
		}

		checkCtx, cancel := context.WithTimeout(ctx, timeout)
		err := s.connector.Validate(checkCtx, scope)

		cancel()

		if err != nil {
			return toolPage{}, ErrInvalidRequest
		}

		if err := s.checkExecutable(ctx, u.ID, scope); err != nil {
			return toolPage{}, err
		}
	}

	return discoverPage(authorizedCatalog(catalog, run.ConfigVersion), run.ID.String(), cursor, limit)
}
