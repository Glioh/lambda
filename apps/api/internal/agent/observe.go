package agent

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/user"
)

// ErrCursorReset reports a Last-Event-ID beyond the run's committed events; the full sequence is
// returned alongside it.
var ErrCursorReset = errors.New("agent event cursor reset")

// RunEvent is one entry of a run's replayable event projection (AH7.4). Events are derived from
// committed records, so every observer — including one reconnecting after a browser close —
// sees the same sequence; Seq is a stable 1-based cursor. Events carry no tool payloads.
type RunEvent struct {
	Seq  int    `json:"seq"`
	Type string `json:"type" enum:"model.recorded,approval.requested,approval.decided,tool.started,tool.completed,run.terminal"`
	// Name is the model outcome, the tool name or the terminal status.
	Name string `json:"name" maxLength:"128"`
	// Detail is a failure code or terminal reason, never content.
	Detail string `json:"detail,omitempty" maxLength:"128"`
}

// RunEvents returns the events after cursor `after` and whether the run is terminal. Observation
// never blocks or changes execution; a cursor beyond the end returns no events.
func (s *Service) RunEvents(ctx context.Context, u user.User, runID uuid.UUID, after int) ([]RunEvent, Run, error) {
	run, err := s.Get(ctx, u, runID)
	if err != nil {
		return nil, Run{}, err
	}

	facts, err := s.q.ListAgentRunFacts(ctx, runID)
	if err != nil {
		return nil, Run{}, err
	}

	events := make([]RunEvent, 0, 2*len(facts)+1)
	add := func(kind, name, detail string) {
		events = append(events, RunEvent{Seq: len(events) + 1, Type: kind, Name: name, Detail: detail})
	}

	for _, f := range facts {
		switch f.Kind {
		case "model":
			add("model.recorded", f.Name, f.State)
			continue
		case "approval":
			add("approval.requested", f.Name, "")

			// Consumption follows approval; report the decision, which never changes afterwards.
			switch f.State {
			case "pending":
			case "consumed":
				add("approval.decided", f.Name, "approved")
			default:
				add("approval.decided", f.Name, f.State)
			}

			continue
		}

		add("tool.started", f.Name, "")

		if f.State == "completed" {
			add("tool.completed", f.Name, "")
		}
	}

	if run.Status != "running" {
		var result struct {
			Reason string `json:"reason"`
		}

		_ = json.Unmarshal(run.TerminalResult, &result)
		add("run.terminal", run.Status, result.Reason)
	}

	if after > len(events) {
		// A cursor from beyond this run's projection cannot be honored: replay from the start
		// with ErrCursorReset so the observer can discard what it showed.
		return events, run, ErrCursorReset
	}

	if after < 0 || after == len(events) {
		return []RunEvent{}, run, nil
	}

	return events[after:], run, nil
}
