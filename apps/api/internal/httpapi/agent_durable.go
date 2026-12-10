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

	if _, _, err := s.agentRuns.RunEvents(ctx, u, id, after); err != nil {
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
