package config

import (
	"strings"
	"testing"
	"time"
)

func TestDatabasePoolDefaultsPerRole(t *testing.T) {
	pools, err := LoadDatabasePools(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}

	if pools.API != DefaultAPIPool() || pools.Worker != DefaultWorkerPool() {
		t.Fatalf("unset environment changed the defaults: %+v", pools)
	}

	for _, p := range []DatabasePool{pools.API, pools.Worker} {
		if err := p.Validate(); err != nil {
			t.Fatalf("default pool invalid: %v", err)
		}
	}

	if pools.Worker.MaxConns >= pools.API.MaxConns {
		t.Fatal("worker default should be smaller than the API default")
	}
}

func TestDatabasePoolOverrides(t *testing.T) {
	env := map[string]string{
		"DATABASE_MAX_CONNS":           "6",
		"DATABASE_MIN_CONNS":           "0",
		"DATABASE_MAX_CONN_LIFETIME":   "1h",
		"DATABASE_MAX_CONN_IDLE_TIME":  "90s",
		"DATABASE_HEALTH_CHECK_PERIOD": "15s",
	}

	pools, err := LoadDatabasePools(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}

	want := DatabasePool{
		MaxConns: 6, MinConns: 0, MaxConnLifetime: time.Hour,
		MaxConnIdleTime: 90 * time.Second, HealthCheckPeriod: 15 * time.Second,
	}
	if pools.API != want || pools.Worker != want {
		t.Fatalf("overrides not applied to both roles: %+v", pools)
	}

	// A partial override keeps each role's other defaults.
	pools, err = LoadDatabasePools(func(key string) string {
		if key == "DATABASE_MAX_CONN_IDLE_TIME" {
			return "1m"
		}

		return ""
	})
	if err != nil {
		t.Fatal(err)
	}

	if pools.API.MaxConns != DefaultAPIPool().MaxConns || pools.Worker.MaxConns != DefaultWorkerPool().MaxConns ||
		pools.API.MaxConnIdleTime != time.Minute {
		t.Fatalf("partial override: %+v", pools)
	}
}

func TestDatabasePoolValidation(t *testing.T) {
	for _, tt := range []struct {
		name, key, value, role string
	}{
		{"non-numeric max", "DATABASE_MAX_CONNS", "many", ""},
		{"zero max", "DATABASE_MAX_CONNS", "0", "API"},
		{"negative max", "DATABASE_MAX_CONNS", "-1", "API"},
		{"max above bound", "DATABASE_MAX_CONNS", "201", "API"},
		{"max overflows int32", "DATABASE_MAX_CONNS", "4294967296", ""},
		{"negative min", "DATABASE_MIN_CONNS", "-1", "API"},
		// 12 fits the API default max (16) but not the worker's (10): the role is named.
		{"min above worker max", "DATABASE_MIN_CONNS", "12", "worker"},
		{"bare number lifetime", "DATABASE_MAX_CONN_LIFETIME", "30", ""},
		{"short lifetime", "DATABASE_MAX_CONN_LIFETIME", "30s", "API"},
		{"long lifetime", "DATABASE_MAX_CONN_LIFETIME", "48h", "API"},
		{"short idle", "DATABASE_MAX_CONN_IDLE_TIME", "1s", "API"},
		{"idle above lifetime", "DATABASE_MAX_CONN_IDLE_TIME", "2h", "API"},
		{"zero health check", "DATABASE_HEALTH_CHECK_PERIOD", "0s", "API"},
		{"long health check", "DATABASE_HEALTH_CHECK_PERIOD", "1h", "API"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := LoadDatabasePools(func(key string) string {
				if key == tt.key {
					return tt.value
				}

				return ""
			})
			if err == nil {
				t.Fatal("accepted")
			}

			if !strings.Contains(err.Error(), tt.key) {
				t.Fatalf("error does not name %s: %v", tt.key, err)
			}

			if tt.role != "" && !strings.Contains(err.Error(), tt.role+" database pool") {
				t.Fatalf("error does not name the %s role: %v", tt.role, err)
			}
		})
	}
}

func TestLoadIncludesDatabasePools(t *testing.T) {
	env := map[string]string{
		"DATABASE_URL":       "postgresql://localhost/lambda",
		"WORKOS_CLIENT_ID":   "client_test",
		"WORKOS_API_KEY":     "sk_test_placeholder",
		"DATABASE_MAX_CONNS": "8",
	}

	cfg, err := Load(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}

	if cfg.DatabasePools.API.MaxConns != 8 || cfg.DatabasePools.Worker.MaxConns != 8 {
		t.Fatalf("pools: %+v", cfg.DatabasePools)
	}

	env["DATABASE_MAX_CONNS"] = "0"

	if _, err := Load(func(key string) string { return env[key] }); err == nil {
		t.Fatal("Load accepted an invalid pool")
	}
}
