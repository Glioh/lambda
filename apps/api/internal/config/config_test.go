package config

import (
	"log/slog"
	"testing"
)

func TestLoad(t *testing.T) {
	for _, tt := range []struct {
		name       string
		env        map[string]string
		address    string
		level      slog.Level
		invalid    bool
		noDatabase bool
	}{
		{name: "defaults", address: "localhost:4000"},
		{name: "fallback", env: map[string]string{"HOST": "0.0.0.0", "PORT": "4100", "LOG_LEVEL": "debug"}, address: "0.0.0.0:4100", level: slog.LevelDebug},
		{name: "API overrides fallback", env: map[string]string{"API_HOST": "::1", "HOST": "ignored", "API_PORT": "4200", "PORT": "invalid"}, address: "[::1]:4200"},
		{name: "non-numeric port", env: map[string]string{"API_PORT": "abc"}, invalid: true},
		{name: "zero port", env: map[string]string{"API_PORT": "0"}, invalid: true},
		{name: "negative port", env: map[string]string{"API_PORT": "-1"}, invalid: true},
		{name: "large port", env: map[string]string{"API_PORT": "65536"}, invalid: true},
		{name: "missing DATABASE_URL", noDatabase: true, invalid: true},
		{name: "invalid log level", env: map[string]string{"LOG_LEVEL": "noisy"}, invalid: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Load(func(key string) string {
				if key == "DATABASE_URL" && !tt.noDatabase {
					return "postgresql://localhost/lambda"
				}
				return tt.env[key]
			})
			if (err != nil) != tt.invalid {
				t.Fatalf("Load() error = %v, want invalid %v", err, tt.invalid)
			}
			if !tt.invalid && (cfg.Address != tt.address || cfg.LogLevel != tt.level || cfg.DatabaseURL == "") {
				t.Fatalf("Load() = %+v, want address %s and level %s", cfg, tt.address, tt.level)
			}
		})
	}
}
