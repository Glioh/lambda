package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

type agentRunRequest struct {
	ChatID   string `json:"chatId" format:"uuid"`
	Task     string `json:"task" minLength:"1" maxLength:"32768"`
	Scenario string `json:"scenario" enum:"zero,one,batch"`
}

type agentExecuteRequest struct {
	Task     string `json:"task" minLength:"1" maxLength:"32768"`
	Scenario string `json:"scenario" enum:"zero,one,batch"`
}

type agentRunPath struct {
	RunID string `path:"runId" format:"uuid"`
}

type agentStartInput struct {
	Body           agentRunRequest
	IdempotencyKey string `header:"Idempotency-Key" minLength:"1" maxLength:"255" pattern:"^[!-~]+$"`
}

type agentExecuteInput struct {
	RunID          string `path:"runId" format:"uuid"`
	Body           agentExecuteRequest
	IdempotencyKey string `header:"Idempotency-Key" minLength:"1" maxLength:"255" pattern:"^[!-~]+$"`
}

type agentRunOutput struct{ Body AgentRun }

// AgentRun is the bounded public projection; internal attempts and provider data stay private.
type AgentRun struct {
	ID      string `json:"id" format:"uuid"`
	ChatID  string `json:"chatId" format:"uuid"`
	Status  string `json:"status" enum:"created,running,succeeded,failed,budget_exhausted,cancelled,incomplete,superseded"`
	Outcome string `json:"outcome,omitempty"`
	Reason  string `json:"reason,omitempty" maxLength:"128"`
	Result  string `json:"result,omitempty" maxLength:"32768"`
}

func publicAgentRun(run agent.Run) AgentRun {
	status := run.Status
	if status == "running" && !run.ExecutionClaimed {
		status = "created"
	}

	out := AgentRun{ID: run.ID.String(), ChatID: run.ChatID.String(), Status: status}

	var result struct {
		Outcome string `json:"outcome"`
		Reason  string `json:"reason"`
		Content string `json:"content"`
	}
	if len(run.TerminalResult) != 0 && json.Unmarshal(run.TerminalResult, &result) == nil {
		out.Outcome, out.Reason, out.Result = result.Outcome, result.Reason, result.Content
	}

	return out
}

func (s *Server) agentEnabled(uID string) bool {
	_, ok := s.agentEngineeringUsers[uID]
	return s.agentRuns != nil && ok
}

func (s *Server) startAgent(ctx context.Context, in *agentStartInput) (*agentRunOutput, error) {
	u, err := requestUser(ctx)
	if err != nil {
		return nil, err
	}

	if !s.agentEnabled(u.WorkOSUserID) {
		return nil, huma.Error404NotFound("Not found.")
	}

	if in.Body.Scenario != "zero" && in.Body.Scenario != "one" && in.Body.Scenario != "batch" {
		return nil, huma.Error422UnprocessableEntity("Invalid scenario.")
	}

	chatID, err := parseID(in.Body.ChatID)
	if err != nil {
		return nil, err
	}

	if !validAgentTask(in.Body.Task) {
		return nil, huma.Error422UnprocessableEntity("Task is empty or exceeds the allowed limit.")
	}

	request, _ := json.Marshal(struct {
		Task     string `json:"task"`
		Scenario string `json:"scenario"`
	}{in.Body.Task, in.Body.Scenario})

	run, _, err := s.agentRuns.Start(ctx, u, chatID, in.IdempotencyKey, "mock-v1", request)
	if err != nil {
		return nil, s.agentFailure(ctx, err)
	}

	return &agentRunOutput{Body: publicAgentRun(run)}, nil
}

func (s *Server) getAgent(ctx context.Context, in *agentRunPath) (*agentRunOutput, error) {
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

	run, err := s.agentRuns.Get(ctx, u, id)
	if err != nil {
		return nil, s.agentFailure(ctx, err)
	}

	return &agentRunOutput{Body: publicAgentRun(run)}, nil
}

func (s *Server) cancelAgent(ctx context.Context, in *agentRunPath) (*agentRunOutput, error) {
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

	run, err := s.agentRuns.Cancel(ctx, u, id)
	if err != nil {
		return nil, s.agentFailure(ctx, err)
	}

	return &agentRunOutput{Body: publicAgentRun(run)}, nil
}

func (s *Server) executeAgent(ctx context.Context, in *agentExecuteInput) (*huma.StreamResponse, error) {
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

	run, err := s.agentRuns.ValidateExecution(ctx, u, id, in.IdempotencyKey, request)
	if err != nil {
		return nil, s.agentFailure(ctx, err)
	}

	if run.ConfigVersion != "mock-v1" {
		return nil, s.agentFailure(ctx, agent.ErrInvalidRequest)
	}

	return s.agentEventStream(ctx, u, id, run.ChatID, in.IdempotencyKey, request, in.Body.Scenario), nil
}

func (s *Server) agentEventStream(
	ctx context.Context,
	u user.User,
	id uuid.UUID,
	chatID uuid.UUID,
	key string,
	request []byte,
	scenario string,
) *huma.StreamResponse {
	return &huma.StreamResponse{Body: func(hctx huma.Context) {
		hctx.SetHeader("Content-Type", "text/event-stream")
		hctx.SetHeader("Cache-Control", "no-cache, no-transform")
		hctx.SetHeader("X-Accel-Buffering", "no")
		w := hctx.BodyWriter()

		responseWriter, ok := w.(http.ResponseWriter)
		if !ok {
			return
		}

		controller := http.NewResponseController(responseWriter)

		emit := func(event string, value any) bool {
			return writeAgentEvent(responseWriter, controller, event, value)
		}

		if !emit("agent.state.v1", struct {
			Version int      `json:"version"`
			Run     AgentRun `json:"run"`
		}{1, AgentRun{ID: id.String(), ChatID: chatID.String(), Status: "created"}}) {
			return
		}

		result, executeErr := s.agentRuns.Execute(
			ctx,
			u,
			id,
			key,
			request,
			s.agentModel(scenario),
		)
		if executeErr != nil {
			if !emit("agent.error.v1", struct {
				Version int    `json:"version"`
				Code    string `json:"code"`
			}{1, "persistence_unconfirmed"}) {
				return
			}

			return
		}

		if !emit("agent.state.v1", struct {
			Version int      `json:"version"`
			Run     AgentRun `json:"run"`
		}{1, publicAgentRun(result)}) {
			return
		}

		writeAgentDone(responseWriter, controller)
	}}
}

func validAgentTask(task string) bool {
	return utf8.ValidString(task) && !strings.ContainsRune(task, 0) && strings.TrimSpace(task) != "" &&
		len(task) <= 32<<10
}

func writeAgentEvent(w http.ResponseWriter, controller *http.ResponseController, event string, value any) bool {
	data, err := json.Marshal(value)
	if err != nil || len(data) > 128<<10 {
		return false
	}

	if err := controller.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return false
	}

	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return false
	}

	return controller.Flush() == nil
}

func writeAgentDone(w http.ResponseWriter, controller *http.ResponseController) {
	if controller.SetWriteDeadline(time.Now().Add(5*time.Second)) != nil {
		return
	}

	if _, err := fmt.Fprint(w, "event: agent.done.v1\ndata: [DONE]\n\n"); err != nil {
		return
	}

	if err := controller.Flush(); err != nil {
		return
	}
}

type scriptedAgentModel struct{ scenario string }

func (m scriptedAgentModel) Invoke(ctx context.Context, req ai.InvocationRequest) (ai.InvocationResult, error) {
	if err := ctx.Err(); err != nil {
		return ai.InvocationResult{
			InvocationID: req.InvocationID,
			AttemptID:    req.AttemptID,
			Stop:         ai.StopCancelled,
			Cancelled:    true,
			Err:          err,
		}, err
	}

	toolResult := false

	for _, message := range req.Messages {
		if message.ToolResult != nil {
			toolResult = true
		}
	}

	result := ai.InvocationResult{
		InvocationID: req.InvocationID,
		AttemptID:    req.AttemptID,
		Usage:        ai.Usage{Certainty: ai.UsageFinal},
	}
	if !toolResult && m.scenario != "zero" {
		result.Stop = ai.StopToolCalls
		result.ToolCalls = []ai.ToolCall{
			{ID: "mock-alpha", Name: "mock.v1.read", Arguments: json.RawMessage(`{"key":"alpha"}`)},
		}
		if m.scenario == "batch" {
			result.ToolCalls = append(
				result.ToolCalls,
				ai.ToolCall{ID: "mock-beta", Name: "mock.v1.read", Arguments: json.RawMessage(`{"key":"beta"}`)},
			)
		}

		return result, nil
	}

	result.Stop = ai.StopFinal
	result.Content = []ai.ContentBlock{{Text: "The deterministic mock task completed."}}

	return result, nil
}

func (s *Server) agentFailure(ctx context.Context, err error) error {
	if errors.Is(err, agent.ErrRunNotFound) {
		return huma.Error404NotFound("Agent run not found.")
	}

	if errors.Is(err, agent.ErrIdempotencyMismatch) {
		return huma.Error422UnprocessableEntity("Idempotency-Key was used for a different run.")
	}

	if errors.Is(err, agent.ErrInvalidRequest) {
		return huma.Error422UnprocessableEntity("Invalid agent run request.")
	}

	return s.failure(ctx, err)
}
