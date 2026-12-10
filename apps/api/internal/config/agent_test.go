package config

import "testing"

func TestDurableAgentModeRequiresTemporal(t *testing.T) {
	env := map[string]string{
		"DATABASE_URL": "fixture", "WORKOS_CLIENT_ID": "fixture", "WORKOS_API_KEY": "fixture",
		"AGENT_DURABLE_ENABLED": "true",
	}

	if _, err := Load(func(key string) string { return env[key] }); err == nil {
		t.Fatal("durable execution accepted without a workflow engine")
	}

	env["TEMPORAL_ADDRESS"] = "localhost:7233"

	cfg, err := Load(func(key string) string { return env[key] })
	if err != nil || !cfg.AgentDurableEnabled || !cfg.Temporal.Enabled() || cfg.Temporal.Namespace != "default" {
		t.Fatalf("cfg=%+v err=%v", cfg.Temporal, err)
	}

	env["TEMPORAL_ADDRESS"] = "no-port"

	if _, err := Load(func(key string) string { return env[key] }); err == nil {
		t.Fatal("malformed TEMPORAL_ADDRESS accepted")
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
