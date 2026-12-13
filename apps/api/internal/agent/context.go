package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/artifact"
)

var (
	errContextBudget = errors.New("agent context budget exceeded")
	errContinuation  = errors.New("unsupported agent continuation")
)

// SetContextArtifacts enables bounded offloading before serving requests. No object
// storage or paid provider is enabled by this setter; the caller supplies its owner.
func (s *Service) SetContextArtifacts(owner *artifact.Service) { s.contextArtifacts = owner }

type runContext struct {
	scope        runScope
	route        ai.ContinuationRoute
	continuation *ai.Continuation
	references   map[string]json.RawMessage
	// durable derives each offloaded result's Artifact identity from the run and call, so a
	// retried activity republishes nothing (ADR 0017).
	durable bool
}

func continuationDigest(value *ai.Continuation) string {
	if value == nil {
		return ""
	}

	raw, _ := json.Marshal(value)
	hash := sha256.Sum256(raw)

	return hex.EncodeToString(hash[:])
}

func modelRoute(model ai.InvocationModel) ai.ContinuationRoute {
	if supported, ok := model.(ai.ContinuationModel); ok {
		return supported.ContinuationRoute()
	}

	return ai.ContinuationRoute{}
}

func cloneContinuation(value *ai.Continuation) *ai.Continuation {
	if value == nil {
		return nil
	}

	cloned := *value
	if value.Bytes != nil {
		cloned.Bytes = append([]byte{}, value.Bytes...)
	}

	return &cloned
}

func (c *runContext) accept(scope runScope, model ai.InvocationModel, value *ai.Continuation) error {
	if scope != c.scope || modelRoute(model) != c.route {
		return errContinuation
	}

	if value != nil &&
		(c.route.Provider == "" || c.route.Model == "" || c.route.Version == "" || value.Provider != c.route.Provider || value.Version != c.route.Version || len(value.Bytes) > maxResultBytes) {
		return errContinuation
	}

	c.continuation = cloneContinuation(value)

	return nil
}

// prepare keeps every call/result pair and task instruction. Only complete tool result
// bodies are replaced, oldest first, with committed same-run references. Nothing is sliced.
func (s *Service) prepareContext(
	ctx context.Context,
	c *runContext,
	request ai.InvocationRequest,
	limit int,
) (ai.InvocationRequest, error) {
	request.Continuation = cloneContinuation(c.continuation)
	if ai.ValidateInvocation(
		request,
		ai.InvocationResult{
			InvocationID: request.InvocationID,
			AttemptID:    request.AttemptID,
			Stop:         ai.StopFinal,
			Usage:        ai.Usage{Certainty: ai.UsageUnknown},
		},
	) != nil {
		return request, ErrInvalidRequest
	}

	request, used := c.cloneMessages(request)
	if len(c.references) > 0 {
		request.Tools = appendContextReadTool(request.Tools)
	}
	// Opaque state can depend on the exact earlier protocol. Do not rewrite it without
	// a provider-specific compaction contract; bounded failure is safer than invalid resume.
	if request.Continuation != nil && invocationRequestBytes(request) > limit {
		return request, errContextBudget
	}

	for i, tool := range request.Tools {
		request.Tools[i].Parameters = append(json.RawMessage(nil), tool.Parameters...)
		if invocationRequestBytes(request) > limit && used[tool.Name] {
			request.Tools[i].Description = ""
		}
	}

	for i, msg := range request.Messages {
		if invocationRequestBytes(request) <= limit {
			return request, nil
		}

		if s.contextArtifacts == nil || msg.ToolResult == nil || len(msg.ToolResult.Value) < 512 {
			continue
		}

		if _, ok := c.references[msg.ToolResult.CallID]; ok {
			continue
		}

		ref, err := s.referenceContextResult(ctx, c, msg.ToolResult)
		if err != nil {
			return request, err
		}

		request.Messages[i].ToolResult = &ai.ToolResult{
			CallID: msg.ToolResult.CallID,
			Value:  append(json.RawMessage(nil), ref...),
		}
		request.Tools = appendContextReadTool(request.Tools)
	}

	if invocationRequestBytes(request) > limit {
		return request, errContextBudget
	}

	return request, nil
}

func appendContextReadTool(tools []ai.ToolDefinition) []ai.ToolDefinition {
	for _, tool := range tools {
		if tool.Name == contextReadTool {
			return tools
		}
	}

	d := contextReadDescriptor()

	return append(
		append([]ai.ToolDefinition(nil), tools...),
		ai.ToolDefinition{
			Name:        d.Name,
			Description: d.Description,
			Parameters:  append(json.RawMessage(nil), d.InputSchema...),
		},
	)
}

func (c *runContext) cloneMessages(request ai.InvocationRequest) (ai.InvocationRequest, map[string]bool) {
	request.Messages = append([]ai.InvocationMessage(nil), request.Messages...)
	used := map[string]bool{}

	for i, msg := range request.Messages {
		request.Messages[i].ToolCalls = cloneCalls(msg.ToolCalls)
		for _, call := range msg.ToolCalls {
			used[call.Name] = true
		}

		if msg.ToolResult == nil {
			continue
		}

		request.Messages[i].ToolResult = &ai.ToolResult{
			CallID: msg.ToolResult.CallID,
			Value:  append(json.RawMessage(nil), msg.ToolResult.Value...),
		}
		if ref, ok := c.references[msg.ToolResult.CallID]; ok {
			request.Messages[i].ToolResult = &ai.ToolResult{
				CallID: msg.ToolResult.CallID,
				Value:  append(json.RawMessage(nil), ref...),
			}
		}
	}

	request.Tools = append([]ai.ToolDefinition(nil), request.Tools...)

	return request, used
}

// durableContextArtifactID is the stable identity of one offloaded tool result. Call IDs are
// unique within a run's history, so one result maps to exactly one Artifact.
func durableContextArtifactID(runID uuid.UUID, callID string) uuid.UUID {
	return uuid.NewSHA1(runID, []byte("agent-durable-context:"+callID))
}

func (s *Service) referenceContextResult(
	ctx context.Context,
	c *runContext,
	result *ai.ToolResult,
) (json.RawMessage, error) {
	if err := s.checkExecutable(ctx, c.scope.userID, c.scope); err != nil {
		return nil, err
	}

	var (
		meta artifact.Metadata
		err  error
	)

	if c.durable {
		id := durableContextArtifactID(c.scope.runID, result.CallID)
		meta, err = s.contextArtifacts.PublishJSONOnce(
			ctx, c.scope.userID, c.scope.runID, id, "tool-result-"+id.String()+".json", result.Value,
		)
	} else {
		meta, err = s.contextArtifacts.PublishJSON(
			ctx,
			c.scope.userID,
			c.scope.runID,
			"tool-result-"+uuid.NewString()+".json",
			result.Value,
		)
	}

	if transientDurable(ctx, err) && !errors.Is(err, artifact.ErrInvalid) &&
		!errors.Is(err, artifact.ErrPublicationIncomplete) && !errors.Is(err, artifact.ErrRunNotActive) &&
		!errors.Is(err, artifact.ErrNotFound) {
		return nil, err
	}

	if err != nil {
		return nil, ErrToolBackend
	}

	if err := s.checkExecutable(ctx, c.scope.userID, c.scope); err != nil {
		return nil, err
	}

	ref, _ := json.Marshal(struct {
		Artifact uuid.UUID `json:"artifact_id"`
		Bytes    int64     `json:"byte_size"`
		Hash     string    `json:"sha256"`
		Omitted  bool      `json:"content_omitted"`
		Read     string    `json:"read_tool"`
	}{meta.ID, meta.ByteSize, hex.EncodeToString(meta.SHA256), true, contextReadTool})

	if c.references == nil {
		c.references = map[string]json.RawMessage{}
	}

	c.references[result.CallID] = ref

	return ref, nil
}
