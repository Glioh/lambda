package agent

import (
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/agent/internal/agentdb"
)

func TestUsageAggregationPreservesUnknownAndZero(t *testing.T) {
	attempts := []agentdb.AgentAttempt{
		{UsageCertainty: "partial", UsageInput: 0, UsageDetail: []byte(`{"input_known":true}`)},
	}

	input, output, cache := aggregateUsage(attempts, true)
	if input.Observed == nil || *input.Observed != 0 || input.Certainty != "partial" || output.Observed != nil ||
		cache.Observed != nil {
		t.Fatalf("partial zero/absent: %+v %+v %+v", input, output, cache)
	}

	attempts = append(attempts, agentdb.AgentAttempt{UsageCertainty: "unknown"})

	input, _, _ = aggregateUsage(attempts, true)
	if input.Certainty != "partial" {
		t.Fatal("missing invocation became final")
	}
}

func TestIndependentControlsBlockDiscoveryAndDispatch(t *testing.T) {
	s := &Service{}
	for _, control := range []Controls{{ToolsDisabled: true}, {BlockedTools: []string{mockToolName}}} {
		s.SetControls(control)

		if s.toolAllowed(mockToolName) {
			t.Fatal("mock tool remained enabled")
		}

		if _, ok := s.toolDescriptor(mockToolName, "mock-v1"); ok {
			t.Fatal("dispatch bypassed switch")
		}
	}

	s.SetControls(Controls{ConnectorsDisabled: true})

	if s.toolAllowed("issue_read") || !s.toolAllowed(mockToolName) {
		t.Fatal("connector switch affected wrong capability")
	}

	s.SetControls(Controls{SandboxDisabled: true})

	if s.toolAllowed("codemode") || !s.toolAllowed(mockToolName) {
		t.Fatal("sandbox switch affected wrong capability")
	}

	s.SetControls(Controls{CodeDisabled: true})

	if s.toolAllowed("codemode") {
		t.Fatal("Code Mode switch bypassed")
	}

	s.SetControls(Controls{Disabled: true})

	if s.Available() {
		t.Fatal("master switch ignored")
	}
}
