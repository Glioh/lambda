package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/ai/anthropic"
	"github.com/Glioh/lambda/apps/api/internal/ai/openai"
	"github.com/Glioh/lambda/apps/api/internal/artifact"
	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/sandboxtest"
	"github.com/Glioh/lambda/apps/api/internal/storage/storagetest"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

type continuationFixture struct {
	ai.InvocationModel
	route ai.ContinuationRoute
}

func (m *continuationFixture) ContinuationRoute() ai.ContinuationRoute { return m.route }

func contextScope(run Run) runScope {
	return runScope{
		userID:        run.UserID,
		workspaceID:   run.ProjectWorkspaceID,
		chatID:        run.ChatID,
		runID:         run.ID,
		generationID:  run.GenerationID,
		configVersion: run.ConfigVersion,
	}
}

func contextRequest() ai.InvocationRequest {
	return ai.InvocationRequest{
		InvocationID: uuid.NewString(),
		AttemptID:    uuid.NewString(),
		Messages: []ai.InvocationMessage{
			{Role: ai.RoleUser, Content: "Keep this task exactly."},
			{
				Role: ai.RoleAssistant,
				ToolCalls: []ai.ToolCall{
					{ID: "a", Name: recordsToolName, Arguments: json.RawMessage(`{"seed":1}`)},
					{ID: "b", Name: recordsToolName, Arguments: json.RawMessage(`{"seed":2}`)},
				},
			},
			{
				Role: ai.RoleTool,
				ToolResult: &ai.ToolResult{
					CallID: "a",
					Value:  json.RawMessage(`{"data":"` + strings.Repeat("old", 1500) + `"}`),
				},
			},
			{Role: ai.RoleTool, ToolResult: &ai.ToolResult{CallID: "b", Value: json.RawMessage(`{"data":"latest"}`)}},
		},
		Tools: []ai.ToolDefinition{
			{Name: recordsToolName, Description: "records", Parameters: json.RawMessage(recordsSchema)},
		},
	}
}

func enableContextArtifacts(t *testing.T, f boundaryFixture) *artifact.Service {
	t.Helper()

	logger := slog.New(slog.DiscardHandler)
	store := storagetest.New()

	sb, err := sandbox.NewService(
		f.pool,
		sandboxtest.NewFiles(),
		sandbox.Config{TemplateID: "test", ConfigVersion: "e2b-restricted-v1", Env: "context"},
		logger,
	)
	if err != nil {
		t.Fatal(err)
	}

	owner, err := artifact.NewService(
		f.pool,
		sb,
		attachment.NewService(f.pool, store, logger),
		store,
		artifact.Limits{},
		logger,
	)
	if err != nil {
		t.Fatal(err)
	}

	f.runs.SetContextArtifacts(owner)

	return owner
}

func startContextRun(t *testing.T, f boundaryFixture) (user.User, Run, string, []byte) {
	t.Helper()
	u, old, _, _, _ := f.start(t, "context-setup-"+uuid.NewString())
	key := "context-" + uuid.NewString()
	request := []byte(`{"task":"read"}`)

	run, _, err := f.runs.Start(t.Context(), u, old.ChatID, key, "mock-v1", request)
	if err != nil {
		t.Fatal(err)
	}

	return u, run, key, request
}

func TestContextReferencesPreservePairsAndAuthorizeChunks(t *testing.T) {
	f := newBoundaryFixture(t)
	owner := enableContextArtifacts(t, f)
	u, run, _, _ := startContextRun(t, f)
	state := &runContext{scope: contextScope(run)}
	request := contextRequest()

	prepared, err := f.runs.prepareContext(t.Context(), state, request, 2048)
	if err != nil {
		t.Fatal(err)
	}

	if invocationRequestBytes(prepared) > 2048 || len(prepared.Messages) != 4 ||
		prepared.Messages[0].Content != request.Messages[0].Content ||
		!bytes.Equal(prepared.Messages[3].ToolResult.Value, request.Messages[3].ToolResult.Value) {
		t.Fatal("context lost task, group or latest result")
	}

	var ref struct {
		ArtifactID uuid.UUID `json:"artifact_id"`
		Omitted    bool      `json:"content_omitted"`
	}
	if json.Unmarshal(prepared.Messages[2].ToolResult.Value, &ref) != nil || !ref.Omitted ||
		ref.ArtifactID == uuid.Nil {
		t.Fatal("missing explicit reference")
	}

	data, err := owner.Read(t.Context(), u.ID, ref.ArtifactID)
	if err != nil || !bytes.Equal(data.Data, request.Messages[2].ToolResult.Value) {
		t.Fatal("offloaded body changed")
	}

	if len(request.Messages[2].ToolResult.Value) < 4000 {
		t.Fatal("caller history mutated")
	}

	if _, err := f.runs.prepareContext(t.Context(), state, request, 2048); err != nil {
		t.Fatal(err)
	}

	files, err := owner.List(t.Context(), u.ID, run.ID)
	if err != nil || len(files) != 1 {
		t.Fatal("reference was uploaded twice")
	}

	var rebuilt []byte

	for offset := 0; ; {
		args, _ := json.Marshal(contextReadInput{ArtifactID: ref.ArtifactID, Offset: offset})
		raw, err := f.runs.readContextResult(t.Context(), state.scope, args)
		if err != nil || validateContextReadOutput(state.scope, raw, args) != nil {
			t.Fatal("invalid authorized chunk")
		}

		var chunk contextReadOutput

		_ = json.Unmarshal(raw, &chunk)
		rebuilt = append(rebuilt, chunk.Text...)
		if chunk.Next == nil {
			break
		}

		offset = *chunk.Next
	}

	if !bytes.Equal(rebuilt, data.Data) {
		t.Fatal("chunk retrieval truncated data")
	}

	args, _ := json.Marshal(contextReadInput{ArtifactID: ref.ArtifactID})
	invocation, attempt := uuid.New(), uuid.New()
	call := ai.ToolCall{ID: "context-read", Name: contextReadTool, Arguments: args}

	modelRequest := ai.InvocationRequest{InvocationID: invocation.String(), AttemptID: attempt.String()}
	modelResult := ai.InvocationResult{
		InvocationID: invocation.String(),
		AttemptID:    attempt.String(),
		Stop:         ai.StopToolCalls,
		Usage:        ai.Usage{Certainty: ai.UsageFinal},
		ToolCalls:    []ai.ToolCall{call},
	}
	if _, err := f.runs.RecordAttempt(
		t.Context(),
		u,
		run.ID,
		invocation,
		attempt,
		1,
		modelRequest,
		modelResult,
		nil,
	); err != nil {
		t.Fatal(err)
	}

	if _, err := f.runs.DispatchTool(t.Context(), u, run.ID, invocation, attempt, call); err != nil {
		t.Fatal("trusted context read failed")
	}

	foreign := state.scope
	foreign.userID = uuid.New()
	if _, err := f.runs.readContextResult(t.Context(), foreign, args); err == nil {
		t.Fatal("foreign User read reference")
	}

	foreign = state.scope
	foreign.runID = uuid.New()
	if _, err := f.runs.readContextResult(t.Context(), foreign, args); err == nil {
		t.Fatal("another run read reference")
	}

	prepared.Messages[1].ToolCalls[0].Arguments[0] = 'x'
	if request.Messages[1].ToolCalls[0].Arguments[0] != '{' {
		t.Fatal("protocol arguments shared mutable bytes")
	}

	if _, err := f.runs.Finalize(t.Context(), u, run.ID, "cancelled", ""); err != nil {
		t.Fatal(err)
	}

	if _, err := f.runs.DispatchTool(t.Context(), u, run.ID, invocation, attempt, call); err == nil {
		t.Fatal("cancelled run replayed a context read")
	}
}

func TestContextLimitsAndPrivateContinuation(t *testing.T) {
	for _, provider := range []string{"openai-fixture", "anthropic-fixture"} {
		t.Run(provider, func(t *testing.T) {
			model := &continuationFixture{
				route: ai.ContinuationRoute{Provider: provider, Model: "synthetic-model", Version: "fixture-v1"},
			}
			scope := runScope{userID: uuid.New(), runID: uuid.New()}

			state := &runContext{scope: scope, route: model.route}
			token := &ai.Continuation{Provider: provider, Version: "fixture-v1", Bytes: []byte("private-opaque-canary")}
			if err := state.accept(scope, model, token); err != nil {
				t.Fatal(err)
			}

			token.Bytes[0] = 'X'
			request := contextRequest()
			service := &Service{}

			prepared, err := service.prepareContext(t.Context(), state, request, 64<<10)
			if err != nil || string(prepared.Continuation.Bytes) != "private-opaque-canary" {
				t.Fatal("continuation changed")
			}

			prepared.Continuation.Bytes[0] = 'Y'
			if string(state.continuation.Bytes) != "private-opaque-canary" {
				t.Fatal("continuation aliases model input")
			}

			if _, err := service.prepareContext(t.Context(), state, request, 1024); !errors.Is(err, errContextBudget) {
				t.Fatal("signed protocol was rewritten to fit")
			}

			foreign := scope
			foreign.userID = uuid.New()
			if state.accept(foreign, model, token) == nil {
				t.Fatal("cross-User continuation accepted")
			}

			foreign = scope
			foreign.runID = uuid.New()
			if state.accept(foreign, model, token) == nil {
				t.Fatal("cross-run continuation accepted")
			}

			model.route.Model = "other-model"
			if state.accept(scope, model, token) == nil {
				t.Fatal("cross-model continuation accepted")
			}
		})
	}

	service := &Service{}
	request := contextRequest()
	if _, err := service.prepareContext(t.Context(), &runContext{}, request, 1024); !errors.Is(err, errContextBudget) {
		t.Fatal("large required result was silently dropped")
	}

	request.Messages = request.Messages[:3]
	if _, err := service.prepareContext(
		t.Context(),
		&runContext{},
		request,
		64<<10,
	); !errors.Is(
		err,
		ErrInvalidRequest,
	) {
		t.Fatal("partial parallel group accepted")
	}

	if cloneContinuation(nil) != nil || cloneContinuation(&ai.Continuation{Bytes: []byte{}}).Bytes == nil {
		t.Fatal("absent and empty continuation conflated")
	}
}

func TestContextContinuationExecuteRemainsPrivate(t *testing.T) {
	f := newBoundaryFixture(t)
	for _, supported := range []bool{true, false} {
		t.Run(map[bool]string{true: "supported", false: "unsupported"}[supported], func(t *testing.T) {
			u, run, key, request := startContextRun(t, f)
			calls := 0
			token := []byte("private-token-" + uuid.NewString())
			model := &continuationFixture{
				route: ai.ContinuationRoute{Provider: "local", Model: "synthetic", Version: "fixture-v1"},
			}

			model.InvocationModel = codeInvocation(
				func(_ context.Context, req ai.InvocationRequest) (ai.InvocationResult, error) {
					calls++
					result := ai.InvocationResult{
						InvocationID: req.InvocationID,
						AttemptID:    req.AttemptID,
						Usage:        ai.Usage{Certainty: ai.UsageFinal},
					}
					if calls == 1 {
						if req.Continuation != nil {
							t.Fatal("run inherited another continuation")
						}

						result.Stop = ai.StopToolCalls
						result.ToolCalls = []ai.ToolCall{
							{ID: "first", Name: mockToolName, Arguments: json.RawMessage(`{"key":"alpha"}`)},
						}
						result.Continuation = &ai.Continuation{Provider: "local", Version: "fixture-v1", Bytes: token}
					} else {
						if req.Continuation == nil || !bytes.Equal(req.Continuation.Bytes, token) {
							t.Fatal("continuation not forwarded")
						}

						result.Stop = ai.StopFinal
						result.Content = []ai.ContentBlock{{Text: "done"}}
					}

					return result, nil
				},
			)

			var invoke ai.InvocationModel = model
			if !supported {
				invoke = model.InvocationModel
			}

			result, err := f.runs.Execute(t.Context(), u, run.ID, key, request, invoke)
			if err != nil {
				t.Fatal(err)
			}

			if supported && result.Status != "succeeded" ||
				!supported && (result.Status != "incomplete" || calls != 1) {
				t.Fatalf("wrong continuation outcome %s calls=%d", result.Status, calls)
			}

			var persisted string
			if err := f.pool.QueryRow(t.Context(), `SELECT coalesce(string_agg(result::text,''),'') FROM agent_attempts WHERE run_id=$1`, run.ID).
				Scan(&persisted); err != nil {
				t.Fatal(err)
			}

			if strings.Contains(persisted, string(token)) ||
				strings.Contains(persisted, base64.StdEncoding.EncodeToString(token)) ||
				strings.Contains(persisted, "continuation\"") {
				t.Fatal("private continuation persisted")
			}
		})
	}
}

func TestContextChunkUTF8BoundariesAndOffsets(t *testing.T) {
	f := newBoundaryFixture(t)
	owner := enableContextArtifacts(t, f)
	u, run, _, _ := startContextRun(t, f)
	data, _ := json.Marshal(strings.Repeat("界", 120))

	meta, err := owner.PublishJSON(t.Context(), u.ID, run.ID, "unicode.json", data)
	if err != nil {
		t.Fatal(err)
	}

	args, _ := json.Marshal(contextReadInput{ArtifactID: meta.ID})
	raw, err := f.runs.readContextResult(t.Context(), contextScope(run), args)
	if err != nil || validateContextReadOutput(contextScope(run), raw, args) != nil {
		t.Fatal("UTF-8 boundary invalid")
	}

	var chunk contextReadOutput

	_ = json.Unmarshal(raw, &chunk)
	if chunk.Next == nil || *chunk.Next != 256 || len(chunk.Text) != 256 {
		t.Fatal("unexpected chunk boundary")
	}

	for _, offset := range []int{-1, 2, len(data) + 1} {
		args, _ := json.Marshal(contextReadInput{ArtifactID: meta.ID, Offset: offset})
		if _, err := f.runs.readContextResult(t.Context(), contextScope(run), args); err == nil {
			t.Fatal("invalid offset accepted")
		}
	}

	for _, args := range []string{`{"artifact_id":"` + meta.ID.String() + `"}`, `{"artifact_id":"` + meta.ID.String() + `","offset":null}`, `{"artifact_id":"` + meta.ID.String() + `","offset":0,"offset":1}`} {
		if _, err := parseContextRead([]byte(args)); err == nil {
			t.Fatal("ambiguous offset accepted")
		}
	}
}

func TestContextCompactsNormalizedProviderParallelHistory(t *testing.T) {
	f := newBoundaryFixture(t)
	enableContextArtifacts(t, f)

	for _, provider := range []string{"openai", "anthropic"} {
		t.Run(provider, func(t *testing.T) {
			//nolint:gosec // Provider is one of the two fixed fixture names in this test.
			raw, err := os.ReadFile("../ai/testdata/agent-contract-v1/" + provider + "-wire.json")
			if err != nil {
				t.Fatal(err)
			}

			var fixture struct {
				Scenarios []struct {
					ID         string            `json:"id"`
					Events     []json.RawMessage `json:"events"`
					Terminator string            `json:"terminator"`
				} `json:"scenarios"`
			}
			if err := json.Unmarshal(raw, &fixture); err != nil {
				t.Fatal(err)
			}

			var wire strings.Builder

			for _, scenario := range fixture.Scenarios {
				if scenario.ID != "complete-parallel" {
					continue
				}

				for _, event := range scenario.Events {
					var compact bytes.Buffer
					if err := json.Compact(&compact, event); err != nil {
						t.Fatal(err)
					}

					fmt.Fprintf(&wire, "data: %s\n\n", compact.Bytes())
				}

				if scenario.Terminator != "" {
					fmt.Fprintf(&wire, "data: %s\n\n", scenario.Terminator)
				}
			}

			decode := openai.DecodeOpenAIStream
			if provider == "anthropic" {
				decode = anthropic.DecodeAnthropicStream
			}

			result, err := decode(strings.NewReader(wire.String()), "provider-inv", "provider-attempt")
			if err != nil || len(result.ToolCalls) != 2 {
				t.Fatal("provider fixture did not yield parallel calls")
			}

			_, run, _, _ := startContextRun(t, f)
			request := contextRequest()
			request.Messages[1].ToolCalls = result.ToolCalls
			request.Messages[2].ToolResult.CallID = result.ToolCalls[1].ID

			request.Messages[3].ToolResult.CallID = result.ToolCalls[0].ID
			prepared, err := f.runs.prepareContext(t.Context(), &runContext{scope: contextScope(run)}, request, 2048)
			if err != nil || prepared.Messages[2].ToolResult.CallID != result.ToolCalls[1].ID ||
				prepared.Messages[3].ToolResult.CallID != result.ToolCalls[0].ID {
				t.Fatal("provider call identities lost during compaction")
			}
		})
	}
}

func TestContextPrivateCaptureExcludesContinuation(t *testing.T) {
	dir := t.TempDir()
	token := []byte("private-continuation-canary")

	request := ai.InvocationRequest{
		InvocationID: "private-capture",
		Continuation: &ai.Continuation{Provider: "fixture", Version: "v1", Bytes: token},
	}
	result := ai.InvocationResult{Continuation: request.Continuation}
	if err := writePrivateEvaluation(dir, request, result); err != nil {
		t.Fatal(err)
	}

	//nolint:gosec // Read the test-created fixed filename under t.TempDir.
	data, err := os.ReadFile(dir + "/private-capture.json")
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Contains(data, token) || strings.Contains(string(data), base64.StdEncoding.EncodeToString(token)) {
		t.Fatal("diagnostic capture logged continuation")
	}
}

func TestContextExecuteOffloadsWithoutBreakingParallelPairs(t *testing.T) {
	f := newBoundaryFixture(t)
	owner := enableContextArtifacts(t, f)
	f.runs.SetEvaluationTools(true)
	u, old, _, _, _ := f.start(t, "large-context-setup")
	key := "large-context-" + uuid.NewString()
	request, _ := json.Marshal(map[string]string{"task": strings.Repeat("x", maxContentBytes-8)})

	run, _, err := f.runs.Start(t.Context(), u, old.ChatID, key, evaluationConfig, request)
	if err != nil {
		t.Fatal(err)
	}

	calls := 0
	model := codeInvocation(func(ctx context.Context, req ai.InvocationRequest) (ai.InvocationResult, error) {
		calls++
		result := ai.InvocationResult{
			InvocationID: req.InvocationID,
			AttemptID:    req.AttemptID,
			Usage:        ai.Usage{Certainty: ai.UsageFinal},
		}
		if calls == 1 {
			result.Stop = ai.StopToolCalls

			for seed := 1; seed <= 4; seed++ {
				args, _ := json.Marshal(map[string]int{"seed": seed})
				result.ToolCalls = append(
					result.ToolCalls,
					ai.ToolCall{ID: string(rune('a' + seed)), Name: recordsToolName, Arguments: args},
				)
			}

			return result, nil
		}
		{
			if len(req.Messages) != 6 || len(req.Messages[1].ToolCalls) != 4 ||
				invocationRequestBytes(req) > limitsFor(evaluationConfig).inputBytes {
				t.Fatal("parallel context group broken or over budget")
			}

			var ref struct {
				ArtifactID uuid.UUID `json:"artifact_id"`
			}

			_ = json.Unmarshal(req.Messages[2].ToolResult.Value, &ref)
			if ref.ArtifactID == uuid.Nil {
				t.Fatal("oldest result not offloaded")
			}

			data, err := owner.Read(ctx, u.ID, ref.ArtifactID)
			if err != nil || len(data.Data) < 8000 {
				t.Fatal("complete result not retained")
			}

			var latest fixtureRecords

			_ = json.Unmarshal(req.Messages[5].ToolResult.Value, &latest)
			if latest.Seed != 4 || len(latest.Records) != 48 {
				t.Fatal("latest useful result lost")
			}

			result.Stop = ai.StopFinal
			result.Content = []ai.ContentBlock{{Text: "collected"}}
		}

		return result, nil
	})

	result, err := f.runs.Execute(t.Context(), u, run.ID, key, request, model)
	if err != nil || result.Status != "succeeded" || calls != 2 {
		t.Fatalf("offload loop failed: status=%s calls=%d err=%v", result.Status, calls, err)
	}
}
