package config

import (
	"log/slog"
	"testing"
)

func TestLoad(t *testing.T) {
	required := map[string]string{
		"DATABASE_URL":     "postgresql://localhost/lambda",
		"WORKOS_CLIENT_ID": "client_test",
		"WORKOS_API_KEY":   "sk_test_placeholder",
	}

	for _, tt := range []struct {
		name    string
		env     map[string]string
		address string
		level   slog.Level
		invalid bool
	}{
		{name: "defaults", address: "localhost:4000"},
		{name: "private staging must have an owner", env: map[string]string{"LAMBDA_PRIVATE_STAGING": "1"}, invalid: true},
		{name: "private staging with owner", env: map[string]string{"LAMBDA_PRIVATE_STAGING": "1", "LAMBDA_OWNER_ID": "user_fixture"}, address: "localhost:4000"},
		{name: "fallback", env: map[string]string{"HOST": "0.0.0.0", "PORT": "4100", "LOG_LEVEL": "debug"}, address: "0.0.0.0:4100", level: slog.LevelDebug},
		{name: "API overrides fallback", env: map[string]string{"API_HOST": "::1", "HOST": "ignored", "API_PORT": "4200", "PORT": "invalid"}, address: "[::1]:4200"},
		{name: "agent allowlist", env: map[string]string{"AGENT_ENGINEERING_USERS": " user-a, user-b ,,"}, address: "localhost:4000"},
		{name: "non-numeric port", env: map[string]string{"API_PORT": "abc"}, invalid: true},
		{name: "zero port", env: map[string]string{"API_PORT": "0"}, invalid: true},
		{name: "negative port", env: map[string]string{"API_PORT": "-1"}, invalid: true},
		{name: "large port", env: map[string]string{"API_PORT": "65536"}, invalid: true},
		{name: "signed port", env: map[string]string{"API_PORT": "+80"}, invalid: true},
		{name: "leading zeros", env: map[string]string{"PORT": "0080"}, address: "localhost:80"},
		{name: "bracketed host", env: map[string]string{"API_HOST": "[::1]"}, invalid: true},
		{name: "missing DATABASE_URL", env: map[string]string{"DATABASE_URL": ""}, invalid: true},
		{name: "missing WORKOS_CLIENT_ID", env: map[string]string{"WORKOS_CLIENT_ID": ""}, invalid: true},
		{name: "missing WORKOS_API_KEY", env: map[string]string{"WORKOS_API_KEY": ""}, invalid: true},
		{name: "invalid log level", env: map[string]string{"LOG_LEVEL": "noisy"}, invalid: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Load(func(key string) string {
				if value, ok := tt.env[key]; ok {
					return value
				}

				return required[key]
			})
			if (err != nil) != tt.invalid {
				t.Fatalf("Load() error = %v, want invalid %v", err, tt.invalid)
			}

			if tt.invalid {
				return
			}

			if cfg.Address != tt.address || cfg.LogLevel != tt.level {
				t.Fatalf("Load() = %+v, want address %s and level %s", cfg, tt.address, tt.level)
			}

			if tt.name == "agent allowlist" &&
				(len(cfg.AgentEngineeringUsers) != 2 || cfg.AgentEngineeringUsers[0] != "user-a" || cfg.AgentEngineeringUsers[1] != "user-b") {
				t.Fatalf("agent allowlist = %v", cfg.AgentEngineeringUsers)
			}

			if cfg.DatabaseURL != required["DATABASE_URL"] ||
				cfg.WorkOSClientID != required["WORKOS_CLIENT_ID"] ||
				cfg.WorkOSAPIKey != required["WORKOS_API_KEY"] {
				t.Fatalf("Load() = %+v, want the required values", cfg)
			}
		})
	}
}

func TestDuration(t *testing.T) {
	for _, value := range []string{"1", "600000", "0", "-1", "600001", "garbage"} {
		t.Run(value, func(t *testing.T) {
			_, err := duration(func(string) string { return value }, "CHAT_TIMEOUT_MS", 45000)
			valid := value == "1" || value == "600000"
			if (err == nil) != valid {
				t.Fatalf("duration(%q): %v", value, err)
			}
		})
	}
}
