package database_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/config"
	"github.com/Glioh/lambda/apps/api/internal/database"
)

func TestOpenAppliesPoolBudgetOverURLParameters(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}

	sep := "?"
	if strings.Contains(url, "?") {
		sep = "&"
	}

	budget := config.DefaultWorkerPool()

	pool, err := database.Open(t.Context(), url+sep+"pool_max_conns=50&pool_max_conn_idle_time=1h", budget)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	got := pool.Config()
	if got.MaxConns != budget.MaxConns || got.MinConns != budget.MinConns ||
		got.MaxConnLifetime != budget.MaxConnLifetime || got.MaxConnLifetimeJitter != budget.MaxConnLifetime/10 ||
		got.MaxConnIdleTime != budget.MaxConnIdleTime || got.HealthCheckPeriod != budget.HealthCheckPeriod {
		t.Fatalf("pool config = %+v, want %+v", got, budget)
	}

	// A zero budget keeps the URL's (or pgx's) settings, for tests and one-shot tools.
	raw, err := database.Open(t.Context(), url+sep+"pool_max_conns=3", config.DatabasePool{})
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()

	if raw.Config().MaxConns != 3 || raw.Config().MaxConnIdleTime != 30*time.Minute {
		t.Fatalf("zero budget changed the URL settings: %+v", raw.Config())
	}
}
