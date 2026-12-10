package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/telemetry"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// DurableRuns starts and cancels durable agent workflows (ADR 0017). A nil value disables
// detached execution; request-owned execution is unaffected.
type DurableRuns interface {
	StartAgentRun(ctx context.Context, runID uuid.UUID) (string, error)
	CancelAgentRun(ctx context.Context, runID uuid.UUID) error
	SignalApproval(ctx context.Context, runID uuid.UUID) error
}

const (
	observePoll     = 500 * time.Millisecond
	observeKeep     = 15 * time.Second
	observeMaxAlive = 10 * time.Minute
)

type agentObserveInput struct {
	RunID       string `path:"runId" format:"uuid"`
	LastEventID string `header:"Last-Event-ID" maxLength:"16" pattern:"^[0-9]*$"`
}

func (s *Server) durableRoutes(api huma.API) {
	huma.Register(api, s.protected(api, huma.Operation{
		OperationID: "detachAgentRun", Method: http.MethodPost, Path: "/api/agent-runs/{runId}/detach",
		Summary:       "Execute an agent run durably, independent of this request",
		Tags:          []string{"agent"},
		DefaultStatus: http.StatusAccepted, Errors: []int{404, 422, 503},
	}), s.detachAgent)
	huma.Register(api, s.protected(api, huma.Operation{
		OperationID: "observeAgentRun",
		Method:      http.MethodGet,
		Path:        "/api/agent-runs/{runId}/observe",
		Summary:     "Observe committed run events; resumable with Last-Event-ID",
		Tags:        []string{"agent"},
		Responses: map[string]*huma.Response{"200": {
			Description: "Replayable agent.event.v1 SSE events with monotonic ids",
			Content:     map[string]*huma.MediaType{"text/event-stream": {Schema: &huma.Schema{Type: "string"}}},
		}},
		Errors: []int{404},
	}), s.observeAgent)
	s.approvalRoutes(api)
}

type agentApprovalPath struct {
	RunID      string `path:"runId" format:"uuid"`
	ApprovalID string `path:"approvalId" format:"uuid"`
	Body       struct {
		Decision       string `json:"decision" enum:"approve,deny"`
		ArgumentDigest string `json:"argumentDigest" pattern:"^[0-9a-f]{64}$"`
	}
}

// AgentApproval describes one exact gated tool call awaiting or carrying an owner decision.
type AgentApproval struct {
	ID             string    `json:"id" format:"uuid"`
	ToolName       string    `json:"toolName" maxLength:"128"`
	ToolVersion    string    `json:"toolVersion" maxLength:"64"`
	ArgumentDigest string    `json:"argumentDigest" pattern:"^[0-9a-f]{64}$"`
	Action         string    `json:"action" maxLength:"256"`
	Target         string    `json:"target" maxLength:"256"`
	Impact         string    `json:"impact" maxLength:"256"`
	State          string    `json:"state" enum:"pending,approved,denied,expired,consumed"`
	ExpiresAt      time.Time `json:"expiresAt"`
}

type agentApprovalsOutput struct {
	Body struct {
		Approvals []AgentApproval `json:"approvals" maxItems:"16"`
	}
}

type agentApprovalOutput struct{ Body AgentApproval }

func publicApproval(a agent.Approval) AgentApproval {
	return AgentApproval{
		ID: a.ID.String(), ToolName: a.ToolName, ToolVersion: a.ToolVersion, ArgumentDigest: a.ArgumentDigest,
		Action: a.Action, Target: a.Target, Impact: a.Impact, State: a.State, ExpiresAt: a.ExpiresAt,
	}
}

func (s *Server) approvalRoutes(api huma.API) {
	huma.Register(api, s.protected(api, huma.Operation{
		OperationID: "listAgentApprovals", Method: http.MethodGet, Path: "/api/agent-runs/{runId}/approvals",
		Summary: "List an owned run's approval requests", Tags: []string{"agent"}, Errors: []int{404},
	}), s.listApprovals)
	huma.Register(api, s.protected(api, huma.Operation{
		OperationID: "decideAgentApproval", Method: http.MethodPost,
		Path:    "/api/agent-runs/{runId}/approvals/{approvalId}",
		Summary: "Approve or deny one exact pending tool call", Tags: []string{"agent"},
		Errors: []int{404, 409, 422},
	}), s.decideApproval)
}

func (s *Server) listApprovals(ctx context.Context, in *agentRunPath) (*agentApprovalsOutput, error) {
	u, err := requestUser(ctx)
	if err != nil {
		return nil, err
	}

	if !s.agentEnabled(u.WorkOSUserID) {
		return nil, huma.Error404NotFound("Not found.")
	}

	id, err := parseID(in.RunID)
	if err != nil {
		return nil, err
	}

	approvals, err := s.agentRuns.ListApprovals(ctx, u, id)
	if err != nil {
		return nil, s.agentFailure(ctx, err)
	}

	out := &agentApprovalsOutput{}
	out.Body.Approvals = make([]AgentApproval, 0, len(approvals))

	for _, a := range approvals {
		out.Body.Approvals = append(out.Body.Approvals, publicApproval(a))
	}

	return out, nil
}

func (s *Server) decideApproval(ctx context.Context, in *agentApprovalPath) (*agentApprovalOutput, error) {
	u, err := requestUser(ctx)
	if err != nil {
		return nil, err
	}

	if !s.agentEnabled(u.WorkOSUserID) {
		return nil, huma.Error404NotFound("Not found.")
	}

	runID, err := parseID(in.RunID)
	if err != nil {
		return nil, err
	}

	approvalID, err := parseID(in.ApprovalID)
	if err != nil {
		return nil, err
	}

	a, err := s.agentRuns.DecideApproval(
		ctx,
		u,
		runID,
		approvalID,
		in.Body.Decision == "approve",
		in.Body.ArgumentDigest,
	)

	switch {
	case errors.Is(err, agent.ErrApprovalUnavailable), errors.Is(err, agent.ErrRunTerminal):
		return nil, huma.Error409Conflict("Approval is no longer pending.")
	case errors.Is(err, agent.ErrApprovalMismatch):
		return nil, huma.Error422UnprocessableEntity("Approval does not match the pending call.")
	case err != nil:
		return nil, s.agentFailure(ctx, err)
	}

	// The decision is committed; the workflow also re-reads it when its approval timer fires.
	if s.durable != nil {
		if err := s.durable.SignalApproval(ctx, runID); err != nil {
			telemetry.Logger(ctx).WarnContext(ctx, "approval signal deferred to timer", "error_class", "workflow")
		}
	}

	return &agentApprovalOutput{Body: publicApproval(a)}, nil
}

func (s *Server) detachAgent(ctx context.Context, in *agentExecuteInput) (*agentRunOutput, error) {
	u, err := requestUser(ctx)
	if err != nil {
		return nil, err
	}

	if !s.agentEnabled(u.WorkOSUserID) || s.durable == nil {
		return nil, huma.Error404NotFound("Not found.")
	}

	id, err := parseID(in.RunID)
	if err != nil {
		return nil, err
	}

	if in.Body.Scenario != "zero" && in.Body.Scenario != "one" && in.Body.Scenario != "batch" {
		return nil, huma.Error422UnprocessableEntity("Invalid scenario.")
	}

	if !validAgentTask(in.Body.Task) {
		return nil, huma.Error422UnprocessableEntity("Task is empty or exceeds the allowed limit.")
	}

	request, _ := json.Marshal(struct {
		Task     string `json:"task"`
		Scenario string `json:"scenario"`
	}{in.Body.Task, in.Body.Scenario})

	run, err := s.agentRuns.PrepareDurable(ctx, u, id, in.IdempotencyKey, request)
	if err != nil {
		return nil, s.agentFailure(ctx, err)
	}

	// The durable record is committed; a lost start is repaired by the reconciliation job.
	if _, err := s.durable.StartAgentRun(ctx, id); err != nil {
		telemetry.Logger(ctx).WarnContext(ctx, "durable start deferred to reconciliation", "error_class", "workflow")
	}

	return &agentRunOutput{Body: publicAgentRun(run)}, nil
}

// cancelDurable asks a durable workflow to stop after the run's cancellation committed.
func (s *Server) cancelDurable(ctx context.Context, runID uuid.UUID) {
	if s.durable == nil {
		return
	}

	if err := s.durable.CancelAgentRun(ctx, runID); err != nil {
		telemetry.Logger(ctx).WarnContext(ctx, "durable cancel delivery deferred", "error_class", "workflow")
	}
}

func (s *Server) observeAgent(ctx context.Context, in *agentObserveInput) (*huma.StreamResponse, error) {
	u, err := requestUser(ctx)
	if err != nil {
		return nil, err
	}

	if !s.agentEnabled(u.WorkOSUserID) {
		return nil, huma.Error404NotFound("Not found.")
	}

	id, err := parseID(in.RunID)
	if err != nil {
		return nil, err
	}

	after := 0
	if in.LastEventID != "" {
		after, _ = strconv.Atoi(in.LastEventID)
	}

	if _, _, err := s.agentRuns.RunEvents(ctx, u, id, after); err != nil && !errors.Is(err, agent.ErrCursorReset) {
		return nil, s.agentFailure(ctx, err)
	}

	return &huma.StreamResponse{Body: func(hctx huma.Context) {
		hctx.SetHeader("Content-Type", "text/event-stream")
		hctx.SetHeader("Cache-Control", "no-cache, no-transform")
		hctx.SetHeader("X-Accel-Buffering", "no")

		w, ok := hctx.BodyWriter().(http.ResponseWriter)
		if !ok {
			return
		}

		s.streamRunEvents(ctx, w, http.NewResponseController(w), u, id, after)
	}}, nil
}

// streamRunEvents writes events after the cursor until the run is terminal, the observer leaves
// or the connection reaches its maximum age. Observation only reads; it never blocks a worker.
//
//nolint:gocognit // One poll loop: events, terminal close, keep-alive and cancellation.
func (s *Server) streamRunEvents(
	ctx context.Context, w http.ResponseWriter, controller *http.ResponseController,
	u user.User, runID uuid.UUID, after int,
) {
	ctx, cancel := context.WithTimeout(ctx, observeMaxAlive)
	defer cancel()

	poll := time.NewTicker(observePoll)
	defer poll.Stop()

	lastWrite := time.Now()

	for {
		events, run, err := s.agentRuns.RunEvents(ctx, u, runID, after)
		if errors.Is(err, agent.ErrCursorReset) {
			if !writeAgentEvent(w, controller, "agent.cursor_reset.v1", struct {
				Version int `json:"version"`
			}{1}) {
				return
			}

			err = nil
		}

		if err != nil {
			if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				_ = writeAgentEvent(w, controller, "agent.error.v1", struct {
					Version int    `json:"version"`
					Code    string `json:"code"`
				}{1, "observation_unavailable"})
			}

			return
		}

		for _, event := range events {
			if !writeObservedEvent(w, controller, event) {
				return
			}

			after, lastWrite = event.Seq, time.Now()
		}

		if run.Status != "running" && len(events) == 0 {
			if writeAgentEvent(w, controller, "agent.state.v1", struct {
				Version int      `json:"version"`
				Run     AgentRun `json:"run"`
			}{1, publicAgentRun(run)}) {
				writeAgentDone(w, controller)
			}

			return
		}

		if time.Since(lastWrite) > observeKeep {
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil || controller.Flush() != nil {
				return
			}

			lastWrite = time.Now()
		}

		select {
		case <-ctx.Done():
			return
		case <-poll.C:
		}
	}
}

func writeObservedEvent(w http.ResponseWriter, controller *http.ResponseController, event agent.RunEvent) bool {
	data, err := json.Marshal(struct {
		Version int `json:"version"`
		agent.RunEvent
	}{1, event})
	if err != nil {
		return false
	}

	if controller.SetWriteDeadline(time.Now().Add(5*time.Second)) != nil {
		return false
	}

	if _, err := fmt.Fprintf(w, "id: %d\nevent: agent.event.v1\ndata: %s\n\n", event.Seq, data); err != nil {
		return false
	}

	return controller.Flush() == nil
}
