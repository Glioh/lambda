package config

import "testing"

func TestDurableAgentModeRemainsUnavailable(t *testing.T) {
	_, err := Load(func(key string) string {
		if key == "AGENT_DURABLE_ENABLED" {
			return "true"
		}

		return "fixture"
	})
	if err == nil {
		t.Fatal("unavailable durable execution accepted")
	}
}

func TestAgentControlsDefaultClosedAndIndependent(t *testing.T) {
	env := map[string]string{
		"DATABASE_URL": "fixture", "WORKOS_CLIENT_ID": "fixture", "WORKOS_API_KEY": "fixture",
		"AGENT_TOOLS_DISABLED": "true", "AGENT_BLOCKED_TOOLS": "issue_read,mock.v1.read",
	}

	cfg, err := Load(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}

	if !cfg.AgentCodeDisabled || !cfg.AgentSandboxDisabled || !cfg.AgentToolsDisabled || cfg.AgentDisabled ||
		cfg.AgentConnectorsDisabled ||
		len(cfg.AgentBlockedTools) != 2 {
		t.Fatalf("controls: %+v", cfg)
	}
}
