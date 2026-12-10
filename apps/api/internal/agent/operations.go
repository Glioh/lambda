package agent

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/artifact"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/telemetry"
)

// Controls are independent deny switches; no switch enables paid or durable execution.
// SetControls may be used during service operation. Cleanup and reads remain available.
type Controls struct {
	Disabled           bool
	ToolsDisabled      bool
	ConnectorsDisabled bool
	CodeDisabled       bool
	SandboxDisabled    bool
	BlockedTools       []string
}

// SetControls copies caller-owned slices and cancels active work on a master kill.
func (s *Service) SetControls(c Controls) {
	c.BlockedTools = append([]string(nil), c.BlockedTools...)
	s.controls.Store(&c)

	if c.Disabled {
		s.activeMu.Lock()
		for _, run := range s.activeRuns {
			run.cancel()
		}
		s.activeMu.Unlock()
	}
}

// Available reports admission availability, independent of the HTTP User allowlist.
func (s *Service) Available() bool { c := s.controls.Load(); return c == nil || !c.Disabled }

func (s *Service) toolAllowed(name string) bool {
	c := s.controls.Load()
	if c == nil {
		return true
	}

	if c.Disabled || c.ToolsDisabled {
		return false
	}

	if slices.Contains(c.BlockedTools, name) {
		return false
	}

	if name == "codemode" && (c.CodeDisabled || c.SandboxDisabled) {
		return false
	}

	if c.ConnectorsDisabled &&
		(name == "issue_read" || name == "get_file_contents" || strings.HasPrefix(name, "github.")) {
		return false
	}

	return true
}

type operationCounters struct {
	completed      atomic.Int64
	failed         atomic.Int64
	denied         atomic.Int64
	budget         atomic.Int64
	uncertain      atomic.Int64
	providerFailed atomic.Int64
}

// ReleaseHealth combines process counters with retained owner-derived infrastructure facts.
type ReleaseHealth struct {
	Execution      ExecutionCounters         `json:"execution"`
	StuckPersisted int64                     `json:"stuckPersisted"`
	Sandbox        *sandbox.AllocationHealth `json:"sandbox,omitempty"`
	Storage        *artifact.StorageHealth   `json:"storage,omitempty"`
}

// Health keeps unavailable infrastructure absent, distinct from a healthy zero.
func (s *Service) Health(ctx context.Context) (ReleaseHealth, error) {
	out := ReleaseHealth{Execution: s.Operations()}

	var err error

	out.StuckPersisted, err = s.q.CountStuckAgentRuns(ctx)
	if err != nil {
		return out, err
	}

	if owner, ok := s.releaser.(*sandbox.Service); ok {
		facts, err := owner.Operations(ctx)
		if err != nil {
			return out, err
		}

		out.Sandbox = &facts
	}

	if s.contextArtifacts != nil {
		facts, err := s.contextArtifacts.Operations(ctx)
		if err != nil {
			return out, err
		}

		out.Storage = &facts
	}

	return out, nil
}

// ExecutionCounters exposes fixed counters, never User/run/tool label cardinality.
type ExecutionCounters struct {
	Active          int   `json:"active"`
	Stuck           int   `json:"stuck"`
	Completed       int64 `json:"completed"`
	Failed          int64 `json:"failed"`
	Denied          int64 `json:"denied"`
	BudgetExhausted int64 `json:"budgetExhausted"`
	Uncertain       int64 `json:"uncertain"`
	ProviderFailed  int64 `json:"providerFailed"`
}

// Operations returns process-local diagnostics. Counters reset on process restart.
func (s *Service) Operations() ExecutionCounters {
	out := ExecutionCounters{
		Completed: s.metrics.completed.Load(), Failed: s.metrics.failed.Load(), Denied: s.metrics.denied.Load(),
		BudgetExhausted: s.metrics.budget.Load(), Uncertain: s.metrics.uncertain.Load(),
		ProviderFailed: s.metrics.providerFailed.Load(),
	}
	s.activeMu.Lock()
	for _, run := range s.activeRuns {
		out.Active++
		if time.Since(run.started) > maxRunDuration+cleanupTimeout {
			out.Stuck++
		}
	}
	s.activeMu.Unlock()

	return out
}

func (s *Service) recordOutcome(ctx context.Context, run Run, err error, started time.Time) {
	var terminal struct {
		Reason string `json:"reason"`
	}

	_ = json.Unmarshal(run.TerminalResult, &terminal)
	if terminal.Reason == "provider_error" {
		s.metrics.providerFailed.Add(1)
	}

	outcome := run.Status
	if err != nil {
		outcome = "unconfirmed"

		s.metrics.uncertain.Add(1)
	}

	switch outcome {
	case "succeeded":
		s.metrics.completed.Add(1)
	case "failed":
		s.metrics.failed.Add(1)
	case "budget_exhausted":
		s.metrics.budget.Add(1)
	case "incomplete":
		s.metrics.uncertain.Add(1)
	}

	telemetry.Logger(ctx).
		InfoContext(ctx, "agent execution finished", "outcome", outcome, "latency_ms", time.Since(started).Milliseconds())
}
