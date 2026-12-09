package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/agent/internal/agentdb"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

type targetedLostCommitConn struct {
	net.Conn
	commits *atomic.Int32
	ordinal int32
	drop    bool
}

//nolint:wsl_v5 // Keep the test transport wrappers compact.
func (c *targetedLostCommitConn) Write(p []byte) (int, error) {
	if bytes.Contains(bytes.ToLower(p), []byte("commit")) && c.commits.Add(1) == c.ordinal {
		c.drop = true
	}
	return c.Conn.Write(p)
}

//nolint:wsl_v5 // Keep the test transport wrappers compact.
func (c *targetedLostCommitConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if c.drop && n > 0 {
		c.drop = false
		return 0, io.EOF
	}
	return n, err
}

type boundaryDirectory struct{}

func (boundaryDirectory) LinkExternalID(context.Context, string, uuid.UUID) error { return nil }

type boundaryFixture struct {
	pool  *pgxpool.Pool
	chat  *chat.Service
	runs  *Service
	users *user.Service
}

//nolint:wsl_v5 // Keep the real-PostgreSQL test fixture in one place.
func newBoundaryFixture(t *testing.T) boundaryFixture {
	t.Helper()
	pool := databasetest.New(t)
	users := user.NewService(pool, boundaryDirectory{}, slog.New(slog.DiscardHandler))
	projects, credits := project.NewService(pool), usage.NewService(pool)
	chats := chat.NewService(pool, projects, credits)
	return boundaryFixture{pool: pool, chat: chats, runs: NewService(pool, chats), users: users}
}

//nolint:wsl_v5 // Keep the shared dispatch setup in one place.
func (f boundaryFixture) start(t *testing.T, key string) (user.User, Run, uuid.UUID, uuid.UUID, ai.ToolCall) {
	t.Helper()
	u, err := f.users.Provision(t.Context(), "agent_"+uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	w, err := f.chat.Start(t.Context(), u, "prompt", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(
		t.Context(),
		`UPDATE chats SET pending_generation_id = NULL WHERE id=$1`,
		w.ChatID,
	); err != nil {
		t.Fatal(err)
	}
	run, _, err := f.runs.Start(t.Context(), u, w.ChatID, key, "mock-v1", []byte(`{"task":"read"}`))
	if err != nil {
		t.Fatal(err)
	}
	invocationID, attemptID := uuid.New(), uuid.New()
	call := ai.ToolCall{ID: "provider-call", Name: mockToolName, Arguments: json.RawMessage(`{"key":"alpha"}`)}
	request := ai.InvocationRequest{InvocationID: invocationID.String(), AttemptID: attemptID.String()}
	result := ai.InvocationResult{
		InvocationID: invocationID.String(), AttemptID: attemptID.String(), Stop: ai.StopToolCalls,
		Usage: ai.Usage{Certainty: ai.UsageFinal}, ToolCalls: []ai.ToolCall{call},
	}
	if _, err := f.runs.RecordAttempt(
		t.Context(),
		u,
		run.ID,
		invocationID,
		attemptID,
		1,
		request,
		result,
		nil,
	); err != nil {
		t.Fatal(err)
	}
	return u, run, invocationID, attemptID, call
}

//nolint:wsl_v5 // Keep database assertions direct and local to their tests.
func toolState(t *testing.T, f boundaryFixture, runID, invocationID uuid.UUID, call ai.ToolCall) string {
	t.Helper()
	var state string
	if err := f.pool.QueryRow(t.Context(), `SELECT state FROM agent_tool_executions WHERE run_id=$1 AND invocation_id=$2 AND provider_call_id=$3`, runID, invocationID, call.ID).
		Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

//nolint:wsl_v5 // Keep database assertions direct and local to their tests.
func toolResult(t *testing.T, f boundaryFixture, runID, invocationID uuid.UUID, call ai.ToolCall) []byte {
	t.Helper()
	var result []byte
	if err := f.pool.QueryRow(t.Context(), `SELECT result FROM agent_tool_executions WHERE run_id=$1 AND invocation_id=$2 AND provider_call_id=$3`, runID, invocationID, call.ID).
		Scan(&result); err != nil {
		t.Fatal(err)
	}
	return result
}

//nolint:wsl_v5 // Build one-connection pools for deterministic COMMIT fault ordinals.
func faultPool(t *testing.T, source *pgxpool.Pool, ordinal int32) (*pgxpool.Pool, *atomic.Int32) {
	t.Helper()
	cfg := source.Config()
	cfg.MaxConns = 1
	commits := &atomic.Int32{}
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		var dialer net.Dialer
		conn, err := dialer.DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &targetedLostCommitConn{Conn: conn, commits: commits, ordinal: ordinal}, nil
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, commits
}

//nolint:wsl_v5 // Keep fault injection, persisted-state assertions and replay together.
func TestDispatchToolLostAdmissionCommitAcknowledgementKeepsReservation(t *testing.T) {
	f := newBoundaryFixture(t)
	u, run, invocationID, attemptID, call := f.start(t, "lost-tool-admission")
	pool, commits := faultPool(t, f.pool, 2) // checkExecutable COMMIT, then reservation COMMIT.
	service := NewService(pool, f.chat)
	var backendCalls atomic.Int32
	service.mockBackend = func(context.Context, runScope, ai.ToolCall) (json.RawMessage, error) {
		backendCalls.Add(1)
		return json.RawMessage(`{}`), nil
	}
	if _, err := service.DispatchTool(
		t.Context(),
		u,
		run.ID,
		invocationID,
		attemptID,
		call,
	); !errors.Is(
		err,
		ErrCommitUnconfirmed,
	) {
		t.Fatalf("admission error=%v, want ErrCommitUnconfirmed", err)
	}
	if commits.Load() != 2 || backendCalls.Load() != 0 || toolState(t, f, run.ID, invocationID, call) != "reserved" {
		t.Fatalf(
			"commits=%d backend calls=%d state=%s",
			commits.Load(),
			backendCalls.Load(),
			toolState(t, f, run.ID, invocationID, call),
		)
	}
	request := ai.InvocationRequest{InvocationID: invocationID.String(), AttemptID: attemptID.String()}
	scope := runScope{
		userID: run.UserID, workspaceID: run.ProjectWorkspaceID, chatID: run.ChatID,
		runID: run.ID, generationID: run.GenerationID, configVersion: run.ConfigVersion,
	}
	_, terminal, _, err := f.runs.dispatchCalls(
		t.Context(),
		t.Context(),
		u,
		run.ID,
		scope,
		[]ai.ToolCall{call},
		request,
		map[string]bool{},
		0,
	)
	if !errors.Is(err, ErrToolInProgress) || !strings.Contains(err.Error(), "tool_execution_unconfirmed") ||
		terminal != nil {
		t.Fatalf(
			"reserved replay error=%v terminal=%+v, want explicit unconfirmed with no false terminal",
			err,
			terminal,
		)
	}
	if backendCalls.Load() != 0 || toolState(t, f, run.ID, invocationID, call) != "reserved" {
		t.Fatalf(
			"reserved execution ran again: calls=%d state=%s",
			backendCalls.Load(),
			toolState(t, f, run.ID, invocationID, call),
		)
	}
}

//nolint:wsl_v5 // Keep fault injection, persisted-state assertions and replay together.
func TestDispatchToolLostResultCommitAcknowledgementReplaysCompletedResult(t *testing.T) {
	f := newBoundaryFixture(t)
	u, run, invocationID, attemptID, call := f.start(t, "lost-tool-result")
	pool, commits := faultPool(t, f.pool, 3) // checkExecutable, reservation, then result COMMIT.
	service := NewService(pool, f.chat)
	var backendCalls atomic.Int32
	service.mockBackend = func(_ context.Context, scope runScope, _ ai.ToolCall) (json.RawMessage, error) {
		backendCalls.Add(1)
		return json.Marshal(
			MockResource{
				UserID:        scope.userID,
				ChatID:        scope.chatID,
				RunID:         scope.runID,
				ConfigVersion: scope.configVersion,
				Value:         "mock alpha",
			},
		)
	}
	if _, err := service.DispatchTool(
		t.Context(),
		u,
		run.ID,
		invocationID,
		attemptID,
		call,
	); !errors.Is(
		err,
		ErrCommitUnconfirmed,
	) {
		t.Fatalf("result error=%v, want ErrCommitUnconfirmed", err)
	}
	if commits.Load() != 3 || backendCalls.Load() != 1 || toolState(t, f, run.ID, invocationID, call) != "completed" ||
		len(toolResult(t, f, run.ID, invocationID, call)) == 0 {
		t.Fatalf(
			"commits=%d backend calls=%d state=%s",
			commits.Load(),
			backendCalls.Load(),
			toolState(t, f, run.ID, invocationID, call),
		)
	}
	replay, err := f.runs.DispatchTool(t.Context(), u, run.ID, invocationID, attemptID, call)
	if err != nil || replay.Resource.Value != "mock alpha" || backendCalls.Load() != 1 {
		t.Fatalf("replay=%+v calls=%d err=%v", replay, backendCalls.Load(), err)
	}
}

func TestMCPDispatchUsesTrustedAdmissionAndExactReplay(t *testing.T) {
	f := newBoundaryFixture(t)
	u, run, _, _, _ := f.start(t, "mcp-replay")
	if _, err := f.pool.Exec(
		t.Context(),
		`UPDATE agent_runs SET config_version='github-mcp-v1' WHERE id=$1`,
		run.ID,
	); err != nil {
		t.Fatal(err)
	}

	invocationID, attemptID := uuid.New(), uuid.New()
	call := ai.ToolCall{ID: "mcp-call", Name: "issue_read", Arguments: json.RawMessage(`{"issue_number":82}`)}

	request := ai.InvocationRequest{InvocationID: invocationID.String(), AttemptID: attemptID.String()}
	result := ai.InvocationResult{
		InvocationID: invocationID.String(), AttemptID: attemptID.String(), Stop: ai.StopToolCalls,
		Usage: ai.Usage{Certainty: ai.UsageFinal}, ToolCalls: []ai.ToolCall{call},
	}
	if replay, err := f.runs.RecordAttempt(
		t.Context(),
		u,
		run.ID,
		invocationID,
		attemptID,
		2,
		request,
		result,
		nil,
	); err != nil ||
		replay {
		t.Fatalf("record attempt replay=%v err=%v", replay, err)
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	var serverStarts atomic.Int32

	f.runs.connector = fixtureConnector(func(ctx context.Context) *exec.Cmd {
		serverStarts.Add(1)

		cmd := exec.CommandContext(ctx, executable, "-test.run=^TestMCPFixtureServer$")
		cmd.Env = []string{"LAMBDA_MCP_FIXTURE=good"}

		return cmd
	})

	page, err := f.runs.DiscoverTools(t.Context(), u, run.ID, "", 10)
	if err != nil || len(page.Tools) != 2 || serverStarts.Load() != 1 {
		t.Fatalf("discovery tools=%d starts=%d err=%v", len(page.Tools), serverStarts.Load(), err)
	}

	first, err := f.runs.DispatchTool(t.Context(), u, run.ID, invocationID, attemptID, call)
	if err != nil || string(first.Value) != `{"content":[{"type":"text","text":"fixture issue body"}]}` ||
		serverStarts.Load() != 2 {
		t.Fatalf("dispatch result=%s starts=%d err=%v", first.Value, serverStarts.Load(), err)
	}

	replay, err := f.runs.DispatchTool(t.Context(), u, run.ID, invocationID, attemptID, call)
	if err != nil || !sameJSON(replay.Value, first.Value) || replay.ExecutionID != first.ExecutionID ||
		replay.ArgumentDigest != first.ArgumentDigest || serverStarts.Load() != 2 {
		t.Fatalf("replay result=%s starts=%d err=%v", replay.Value, serverStarts.Load(), err)
	}

	if state := toolState(t, f, run.ID, invocationID, call); state != "completed" {
		t.Fatalf("tool state=%s", state)
	}
}

//nolint:wsl_v5 // Exercise the otherwise unreachable admission ceiling at the owning DB boundary.
func TestReserveToolExecutionEnforcesPersistedAdmissionCap(t *testing.T) {
	f := newBoundaryFixture(t)
	_, run, invocationID, attemptID, _ := f.start(t, "tool-admission-cap")
	scope := runScope{
		userID: run.UserID, workspaceID: run.ProjectWorkspaceID, chatID: run.ChatID,
		runID: run.ID, generationID: run.GenerationID, configVersion: run.ConfigVersion,
	}
	digest := make([]byte, 32)
	for i := range maxToolExecutions {
		call := ai.ToolCall{
			ID:        fmt.Sprintf("reserved-%d", i),
			Name:      mockToolName,
			Arguments: json.RawMessage(`{"key":"alpha"}`),
		}
		if _, err := f.runs.q.CreateAgentToolExecution(t.Context(), agentdb.CreateAgentToolExecutionParams{
			RunID: run.ID, InvocationID: invocationID, AttemptID: attemptID,
			ProviderCallID: call.ID, ToolName: call.Name, ToolVersion: "1",
			ExecutionID: uuid.New(), ArgumentDigest: digest,
		}); err != nil {
			t.Fatal(err)
		}
	}
	call := ai.ToolCall{ID: "over-cap", Name: mockToolName, Arguments: json.RawMessage(`{"key":"alpha"}`)}
	tool, _ := mockToolDescriptor(call.Name)
	_, _, err := f.runs.reserveToolExecution(
		t.Context(),
		scope,
		invocationID,
		attemptID,
		call,
		tool,
		uuid.New(),
		digest,
	)
	if !errors.Is(err, ErrToolBudgetExceeded) {
		t.Fatalf("fifth reservation error=%v, want ErrToolBudgetExceeded", err)
	}
	var count int
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_tool_executions WHERE run_id=$1`, run.ID).
		Scan(&count); err != nil ||
		count != maxToolExecutions {
		t.Fatalf("reservations=%d err=%v, want exactly %d", count, err, maxToolExecutions)
	}
}

//nolint:wsl_v5 // Keep related output rejection scenarios together.
func TestDispatchToolRejectsLateAndInvalidBackendOutput(t *testing.T) {
	for _, test := range []struct {
		name    string
		backend func(context.Context, runScope, ai.ToolCall) (json.RawMessage, error)
		want    error
	}{
		{name: "timeout late output", backend: func(ctx context.Context, scope runScope, _ ai.ToolCall) (json.RawMessage, error) {
			<-ctx.Done()
			return json.Marshal(MockResource{UserID: scope.userID, ChatID: scope.chatID, RunID: scope.runID, ConfigVersion: scope.configVersion, Value: "late"})
		}, want: context.DeadlineExceeded},
		{name: "cancel late output", backend: func(ctx context.Context, scope runScope, _ ai.ToolCall) (json.RawMessage, error) {
			<-ctx.Done()
			return json.Marshal(MockResource{UserID: scope.userID, ChatID: scope.chatID, RunID: scope.runID, ConfigVersion: scope.configVersion, Value: "late"})
		}, want: context.Canceled},
		{name: "oversized", backend: func(context.Context, runScope, ai.ToolCall) (json.RawMessage, error) {
			return json.RawMessage(`"` + string(make([]byte, maxToolResultBytes+1)) + `"`), nil
		}, want: ErrInvalidRequest},
		{name: "wrong scope mutation sentinel", backend: func(_ context.Context, scope runScope, _ ai.ToolCall) (json.RawMessage, error) {
			return json.Marshal(MockResource{UserID: uuid.New(), ChatID: scope.chatID, RunID: scope.runID, ConfigVersion: scope.configVersion, Value: "forged"})
		}, want: ErrInvalidRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newBoundaryFixture(t)
			u, run, invocationID, attemptID, call := f.start(t, "backend-"+strings.ReplaceAll(test.name, " ", "-"))
			service := f.runs
			service.mockBackend = test.backend
			ctx := t.Context()
			cancel := func() {}
			if errors.Is(test.want, context.Canceled) {
				var stop context.CancelFunc
				ctx, stop = context.WithCancel(ctx)
				cancel = stop
				service.mockBackend = func(_ context.Context, scope runScope, _ ai.ToolCall) (json.RawMessage, error) {
					stop()
					return json.Marshal(
						MockResource{
							UserID:        scope.userID,
							ChatID:        scope.chatID,
							RunID:         scope.runID,
							ConfigVersion: scope.configVersion,
							Value:         "late",
						},
					)
				}
			}
			defer cancel()
			if _, err := service.DispatchTool(
				ctx,
				u,
				run.ID,
				invocationID,
				attemptID,
				call,
			); !errors.Is(
				err,
				test.want,
			) {
				t.Fatalf("dispatch error=%v, want %v", err, test.want)
			}
			if state := toolState(t, f, run.ID, invocationID, call); state != "reserved" {
				t.Fatalf("invalid/late result state=%s, want reserved", state)
			}
		})
	}
}

//nolint:wsl_v5 // Keep timeout setup and state assertion together.
func TestDispatchToolBackendTimeoutIsBounded(t *testing.T) {
	f := newBoundaryFixture(t)
	u, run, invocationID, attemptID, call := f.start(t, "backend-timeout")
	f.runs.mockBackend = func(ctx context.Context, scope runScope, _ ai.ToolCall) (json.RawMessage, error) {
		<-ctx.Done()
		return json.Marshal(
			MockResource{
				UserID:        scope.userID,
				ChatID:        scope.chatID,
				RunID:         scope.runID,
				ConfigVersion: scope.configVersion,
				Value:         "late",
			},
		)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, err := f.runs.DispatchTool(
		ctx,
		u,
		run.ID,
		invocationID,
		attemptID,
		call,
	); !errors.Is(
		err,
		context.DeadlineExceeded,
	) {
		t.Fatalf("timeout error=%v", err)
	}
	if state := toolState(t, f, run.ID, invocationID, call); state != "reserved" {
		t.Fatalf("timed out output state=%s, want reserved", state)
	}
}
