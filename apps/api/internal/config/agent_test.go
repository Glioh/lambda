package config

import "testing"

func TestTemporalCloudRequiresExplicitCredentials(t *testing.T) {
	env := map[string]string{"TEMPORAL_ADDRESS": "example.tmprl.cloud:7233"}
	get := func(key string) string { return env[key] }

	if _, err := LoadTemporal(get); err == nil {
		t.Fatal("accepted a cloud endpoint without credentials")
	}

	env["TEMPORAL_API_KEY"] = "fixture"

	if _, err := LoadTemporal(get); err == nil {
		t.Fatal("accepted API key without explicit namespace")
	}

	env["TEMPORAL_NAMESPACE"] = "lambda.staging"

	cfg, err := LoadTemporal(get)
	if err != nil || cfg.APIKey != "fixture" {
		t.Fatalf("expected authenticated Temporal configuration: %v", err)
	}
}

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

func TestDurableLiveModelRequiresARateCard(t *testing.T) {
	env := map[string]string{
		"DATABASE_URL": "fixture", "WORKOS_CLIENT_ID": "fixture", "WORKOS_API_KEY": "fixture",
		"AGENT_DURABLE_ENABLED": "true", "TEMPORAL_ADDRESS": "localhost:7233", "OPENAI_API_KEY": "fixture",
		"AGENT_DURABLE_MODEL": "gpt-mock",
	}

	load := func() (Config, error) { return Load(func(key string) string { return env[key] }) }

	if _, err := load(); err == nil {
		t.Fatal("live durable model accepted without a rate card")
	}

	env["AGENT_DURABLE_RATE_VERSION"] = "v1"
	for _, bad := range []string{"1,2,3", "1,2,3,x", "1,-2,3,4", "1,2,3,4", "10,2,3,2000000"} {
		env["AGENT_DURABLE_RATES"] = bad
		if _, err := load(); err == nil {
			t.Fatalf("rates %q accepted", bad)
		}
	}

	env["AGENT_DURABLE_RATES"] = "150000, 75000, 600000, 30"

	cfg, err := load()
	if err != nil || !cfg.AgentDurableModel.Enabled() || cfg.AgentDurableModel.OutputPerMillion != 600_000 ||
		cfg.AgentDurableModel.SandboxPerSecond != 30 {
		t.Fatalf("cfg=%+v err=%v", cfg.AgentDurableModel, err)
	}

	delete(env, "OPENAI_API_KEY")

	if _, err := load(); err == nil {
		t.Fatal("live durable model accepted without a provider key")
	}
}
