package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/agent/internal/agentdb"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

const (
	codeSchema          = `{"type":"object","properties":{"code":{"type":"string"}},"required":["code"],"additionalProperties":false}`
	codeRuntime         = "v20.9.0"
	codeFrameLimit      = 16 << 10
	codeTranscriptLimit = 64 << 10
	codeResultLimit     = 8 << 10
)

//go:embed code_bootstrap.cjs
var codeBootstrap string

// SetCodeSandbox enables internal Code Mode before serving requests. No production wiring
// enables this by default. The VM must have the accepted restricted template/profile.
func (s *Service) SetCodeSandbox(executor *sandbox.Service) {
	s.codeSandbox = executor
	if executor == nil {
		s.SetRunReleaser(nil)
		return
	}

	s.SetRunReleaser(executor)
}

func codeDescriptor() toolDescriptor {
	return toolDescriptor{
		Name:        "codemode",
		Version:     "1",
		Description: "Submit a JavaScript async function BODY, not a function wrapper. Use a top-level return for selected JSON; return/await any async helper. tools.discover(), tools.schema(name) and tools.invoke(name,args) are synchronous; invoke returns the tool's JSON value, not necessarily an array. Exactly one codemode execution per run: combine all work, including fan-out, in this body with at most three nested read calls.",
		InputSchema: json.RawMessage(
			codeSchema,
		),
		SchemaDigest:   schemaDigest([]byte(codeSchema)),
		OutputContract: "Selected JSON value only.",
		Backend:        "e2b_code",
		Capability:     "code.execute",
		Effect:         "sandbox_local",
		RetryClass:     "no_retry",
		TimeoutMillis:  15000,
		MaxInputBytes:  8 << 10,
		MaxOutputBytes: codeResultLimit,
	}
}

func (s *Service) toolCatalog() []toolDescriptor {
	catalog := fixedToolCatalog()
	if s.codeSandbox != nil {
		catalog = append(catalog, codeDescriptor())
	}

	if s.evaluationTools {
		catalog = append(catalog, recordsDescriptor())
	}

	if s.publicEvaluationTools {
		catalog = append(catalog, publicReadDescriptor())
	}

	if s.contextArtifacts != nil {
		catalog = append(catalog, contextReadDescriptor())
	}

	if s.writeBackend != nil {
		catalog = append(catalog, writeDescriptor())
	}

	filtered := catalog[:0]
	for _, tool := range catalog {
		if s.toolAllowed(tool.Name) {
			filtered = append(filtered, tool)
		}
	}

	return filtered
}

// strictCodeJSON rejects ambiguous top-level envelopes before authorization.
func strictCodeJSON(raw []byte, target any) error {
	if len(raw) == 0 || len(raw) > codeFrameLimit || !utf8.Valid(raw) || bytes.ContainsRune(raw, 0) {
		return ErrInvalidRequest
	}

	d := json.NewDecoder(bytes.NewReader(raw))

	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return ErrInvalidRequest
	}

	seen := map[string]bool{}

	for d.More() {
		token, err := d.Token()
		if err != nil {
			return ErrInvalidRequest
		}

		key, ok := token.(string)
		if !ok || key != strings.ToLower(key) || seen[key] {
			return ErrInvalidRequest
		}

		seen[key] = true

		var value json.RawMessage
		if d.Decode(&value) != nil {
			return ErrInvalidRequest
		}
	}

	if _, err := d.Token(); err != nil {
		return ErrInvalidRequest
	}

	if d.Decode(new(any)) != io.EOF {
		return ErrInvalidRequest
	}

	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()

	if d.Decode(target) != nil {
		return ErrInvalidRequest
	}

	return nil
}

func parseCode(raw []byte) (string, error) {
	var input struct {
		Code string `json:"code"`
	}
	if len(raw) > 8<<10 || strictCodeJSON(raw, &input) != nil || input.Code == "" || len(input.Code) > 4096 {
		return "", ErrInvalidRequest
	}

	return input.Code, nil
}

type codeFrame struct {
	Capability string          `json:"capability"`
	Sequence   int             `json:"sequence"`
	Operation  string          `json:"operation"`
	Name       string          `json:"name,omitempty"`
	Arguments  json.RawMessage `json:"arguments,omitempty"`
	Value      json.RawMessage `json:"value,omitempty"`
}

type codeSession struct {
	svc                    *Service
	scope                  runScope
	invocation, attempt    uuid.UUID
	parent                 ai.ToolCall
	capability, sandboxID  string
	sequence, calls, bytes int
	pending                []byte
	result                 json.RawMessage
	closed                 bool
}

// codeFailure carries only bounded classifications, never guest code or error messages.
type codeFailure struct {
	Stage, Class string
	ExitCode     int
	Err          error
}

func (e *codeFailure) Error() string { return "code execution failed: " + e.Stage + "/" + e.Class }
func (e *codeFailure) Unwrap() error { return e.Err }

func (s *Service) executeCode(
	ctx context.Context,
	scope runScope,
	invocation, attempt uuid.UUID,
	parent ai.ToolCall,
) (value json.RawMessage, failure error) {
	stage := "input"

	defer func() {
		var detail *codeFailure
		if failure != nil && !errors.As(failure, &detail) {
			failure = &codeFailure{Stage: stage, Class: sandbox.ErrorClass(failure), Err: failure}
		}
	}()

	if s.codeSandbox == nil {
		return nil, ErrInvalidRequest
	}

	code, err := parseCode(parent.Arguments)
	if err != nil {
		return nil, err
	}

	if _, err := s.codeSandbox.Allocation(ctx, scope.runID); !errors.Is(err, sandbox.ErrSandboxUnavailable) {
		return nil, ErrInvalidRequest
	}

	session := &codeSession{
		svc:        s,
		scope:      scope,
		invocation: invocation,
		attempt:    attempt,
		parent:     parent,
		capability: uuid.NewString(),
	}
	defer func() { session.closed = true }()

	script := codeScript(ctx, code, session.capability)
	command := `test "$(node --version)" = ` + codeRuntime + ` && node -e 'eval(Buffer.from("` + base64.StdEncoding.EncodeToString(
		[]byte(script),
	) + `","base64").toString())'`
	stage = "sandbox"

	var exchangeFailure error

	res, execErr := s.codeSandbox.Exec(
		ctx,
		scope.runID,
		sandbox.ExecRequest{
			Command:        command,
			Timeout:        15 * time.Second,
			MaxOutputBytes: codeTranscriptLimit,
			Exchange: func(ctx context.Context, stream sandbox.OutputStream, chunk []byte) ([]byte, error) {
				reply, err := session.exchange(ctx, stream, chunk)

				var detail *codeFailure
				if err != nil && !errors.As(err, &detail) {
					err = &codeFailure{Stage: "bridge", Class: sandbox.ErrorClass(err), Err: err}
				}

				exchangeFailure = err

				return reply, err
			},
		},
	)
	session.closed = true

	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()

	cleanupErr := s.codeSandbox.ReleaseRun(cleanupCtx, scope.runID)
	if cleanupErr != nil {
		return nil, &codeFailure{
			Stage: "cleanup",
			Class: sandbox.ErrorClass(cleanupErr),
			Err:   errors.Join(execErr, cleanupErr),
		}
	}

	if execErr != nil {
		if exchangeFailure != nil {
			return nil, exchangeFailure
		}

		return nil, execErr
	}

	if res.Outcome != sandbox.OutcomeCompleted || res.ExitCode != 0 || session.result == nil ||
		len(session.pending) != 0 {
		return nil, &codeFailure{
			Stage:    "runtime",
			Class:    string(res.Outcome),
			ExitCode: res.ExitCode,
			Err:      ErrToolBackend,
		}
	}

	stage = "publication"

	if err := s.checkExecutable(ctx, scope.userID, scope); err != nil {
		return nil, err
	}

	return session.result, nil
}

func (c *codeSession) exchange(ctx context.Context, kind sandbox.OutputStream, chunk []byte) ([]byte, error) {
	if c.closed || ctx.Err() != nil {
		return nil, ErrInvalidRequest
	}

	c.bytes += len(chunk)
	if c.bytes > codeTranscriptLimit {
		return nil, ErrInvalidRequest
	}

	if kind != sandbox.Stdout {
		if c.result != nil {
			return nil, &codeFailure{Stage: "bridge", Class: "stderr_after_return", Err: ErrInvalidRequest}
		}

		return nil, ErrInvalidRequest
	}

	c.pending = append(c.pending, chunk...)

	var replies []byte

	for {
		index := bytes.IndexByte(c.pending, '\n')
		if index < 0 {
			break
		}

		if index > codeFrameLimit {
			return nil, ErrInvalidRequest
		}

		line := c.pending[:index]
		c.pending = c.pending[index+1:]

		reply, err := c.handle(ctx, line)
		if err != nil {
			return nil, err
		}

		replies = append(replies, reply...)
	}

	if len(c.pending) > codeFrameLimit {
		return nil, ErrInvalidRequest
	}

	c.bytes += len(replies)
	if c.bytes > codeTranscriptLimit {
		return nil, ErrInvalidRequest
	}

	return replies, nil
}

func (c *codeSession) handle(ctx context.Context, raw []byte) ([]byte, error) {
	var frame codeFrame

	if c.result != nil {
		return nil, &codeFailure{Stage: "bridge", Class: "post_return_activity", Err: ErrInvalidRequest}
	}

	if c.closed || strictCodeJSON(raw, &frame) != nil ||
		subtle.ConstantTimeCompare([]byte(frame.Capability), []byte(c.capability)) != 1 ||
		frame.Sequence != c.sequence+1 ||
		frame.Sequence > 12 {
		return nil, ErrInvalidRequest
	}

	if err := c.svc.checkExecutable(ctx, c.scope.userID, c.scope); err != nil {
		return nil, err
	}

	a, err := c.svc.codeSandbox.Allocation(ctx, c.scope.runID)
	if err != nil || a.State != "active" || a.UserID != c.scope.userID {
		return nil, ErrInvalidRequest
	}

	if c.sandboxID == "" {
		c.sandboxID = a.ProviderSandboxID
	}

	if c.sandboxID != a.ProviderSandboxID {
		return nil, ErrInvalidRequest
	}

	c.sequence++

	var value any

	switch frame.Operation {
	case "error":
		return nil, codeRuntimeFailure(frame)
	case "discover", "schema":
		value, err = c.discover(ctx, frame)
	case "invoke":
		value, err = c.invoke(ctx, frame)
	case "return":
		if frame.Name != "" || len(frame.Arguments) != 0 || len(frame.Value) == 0 {
			return nil, ErrInvalidRequest
		}

		c.result, err = json.Marshal(struct {
			Value json.RawMessage `json:"value"`
		}{frame.Value})
		if err != nil || len(c.result) > codeResultLimit {
			return nil, ErrInvalidRequest
		}

		return nil, nil
	default:
		return nil, ErrInvalidRequest
	}

	if err != nil {
		return nil, err
	}

	reply, err := json.Marshal(struct {
		Sequence int `json:"sequence"`
		Value    any `json:"value"`
	}{frame.Sequence, value})
	if err != nil || len(reply) > codeFrameLimit {
		return nil, ErrInvalidRequest
	}

	return append(reply, '\n'), nil
}

func codeRuntimeFailure(frame codeFrame) error {
	if len(frame.Arguments) != 0 || len(frame.Value) != 0 {
		return ErrInvalidRequest
	}

	switch frame.Name {
	case "Error", "TypeError", "SyntaxError", "ReferenceError", "RangeError":
		return &codeFailure{Stage: "runtime", Class: frame.Name, Err: ErrToolBackend}
	default:
		return ErrInvalidRequest
	}
}

func (c *codeSession) recordNested(ctx context.Context, call ai.ToolCall) error {
	digest, err := canonicalToolArgumentDigest(call)
	if err != nil {
		return err
	}

	tool, ok := c.svc.toolDescriptor(call.Name, c.scope.configVersion)
	if !ok || tool.Effect != "read" || !authorizedToolDescriptor(tool, len(call.Arguments)) {
		return ErrInvalidRequest
	}

	tx, err := c.svc.pool.Begin(ctx)
	if err != nil {
		return err
	}

	defer func() { _ = tx.Rollback(ctx) }()

	current, err := c.svc.chats.LockAgentPublicationTx(ctx, tx, c.scope.userID, c.scope.chatID)
	if err != nil {
		return err
	}

	q := c.svc.q.WithTx(tx)

	run, err := q.GetAgentRunForUpdate(
		ctx,
		agentdb.GetAgentRunForUpdateParams{ID: c.scope.runID, UserID: c.scope.userID},
	)
	if err != nil {
		return err
	}

	if err := executableRun(run, current, c.scope); err != nil {
		return err
	}

	parent, err := q.GetAgentToolExecution(
		ctx,
		agentdb.GetAgentToolExecutionParams{
			RunID:          c.scope.runID,
			InvocationID:   c.invocation,
			ProviderCallID: c.parent.ID,
			ToolName:       "codemode",
			ToolVersion:    "1",
		},
	)
	if err != nil || parent.State != "reserved" || parent.AttemptID != c.attempt {
		return ErrInvalidRequest
	}

	digestBytes, _ := hex.DecodeString(digest)
	if err := q.CreateAgentNestedCall(
		ctx,
		agentdb.CreateAgentNestedCallParams{
			RunID:          c.scope.runID,
			InvocationID:   c.invocation,
			AttemptID:      c.attempt,
			ParentCallID:   c.parent.ID,
			Sequence:       int32(min(max(c.calls, 1), 3)),
			ProviderCallID: call.ID,
			ToolName:       call.Name,
			ArgumentDigest: digestBytes,
		},
	); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("%w: nested admission", ErrCommitUnconfirmed)
	}

	return nil
}

// codeScript is the guest program: settings, then (in durable runs) the determinism prelude
// that pins the guest's PRNG and clocks to recorded values, then the bridge bootstrap.
func codeScript(ctx context.Context, code, capability string) string {
	settings := map[string]any{"code": code, "capability": capability}

	pinned, durable := ctx.Value(codeDeterminismKey{}).(codeDeterminism)
	if durable {
		settings["seed"], settings["clock"] = pinned.seed, pinned.clock
	}

	encoded, _ := json.Marshal(settings)
	script := "const settings=" + string(encoded) + ";\n"

	if durable {
		script += codeDeterminismPrelude
	}

	return script + codeBootstrap
}

func codeBootstrapDigest() string {
	sum := sha256.Sum256([]byte(codeBootstrap))
	return hex.EncodeToString(sum[:])
}

func (c *codeSession) discover(ctx context.Context, frame codeFrame) (any, error) {
	var value any

	if len(frame.Arguments) != 0 || len(frame.Value) != 0 {
		return nil, ErrInvalidRequest
	}

	page, err := c.svc.DiscoverTools(ctx, user.User{ID: c.scope.userID}, c.scope.runID, "", maxDiscoveryPage)
	if err != nil {
		return nil, err
	}

	tools := make([]toolDescriptor, 0, len(page.Tools))
	for _, tool := range page.Tools {
		if tool.Name != "codemode" {
			tools = append(tools, tool)
		}
	}

	value = tools
	if frame.Operation == "schema" {
		value = nil

		for _, tool := range tools {
			if tool.Name == frame.Name {
				value = tool
			}
		}

		if value == nil {
			return nil, ErrInvalidRequest
		}
	} else if frame.Name != "" {
		return nil, ErrInvalidRequest
	}

	return value, nil
}

func (c *codeSession) invoke(ctx context.Context, frame codeFrame) (any, error) {
	if len(frame.Value) != 0 || frame.Name == "codemode" || c.calls >= 3 {
		return nil, ErrInvalidRequest
	}

	c.calls++
	call := ai.ToolCall{
		ID:        uuid.NewSHA1(c.invocation, []byte(fmt.Sprintf("%s:%d", c.parent.ID, c.calls))).String(),
		Name:      frame.Name,
		Arguments: frame.Arguments,
	}
	if err := c.recordNested(ctx, call); err != nil {
		return nil, err
	}

	result, err := c.svc.DispatchTool(
		ctx,
		user.User{ID: c.scope.userID},
		c.scope.runID,
		c.invocation,
		c.attempt,
		call,
	)
	if err != nil {
		return nil, err
	}

	return result.Value, nil
}
