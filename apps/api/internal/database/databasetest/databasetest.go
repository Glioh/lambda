package databasetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/config"
	"github.com/Glioh/lambda/apps/api/internal/database"
)

const envVar = "TEST_DATABASE_URL"

// WaitUntilBlockedBy waits until another session waits for a lock that holder's session
// holds, so a test can order a concurrent operation after the moment it blocks instead of
// sleeping.
func WaitUntilBlockedBy(tb testing.TB, pool *pgxpool.Pool, holder pgx.Tx) {
	tb.Helper()

	var pid int
	if err := holder.QueryRow(tb.Context(), `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		tb.Fatal(err)
	}

	for deadline := time.Now().Add(10 * time.Second); ; {
		var blocked bool
		if err := pool.QueryRow(tb.Context(), `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity WHERE $1 = ANY (pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
			tb.Fatal(err)
		}

		if blocked {
			return
		}

		if time.Now().After(deadline) {
			tb.Fatal("no session waited for the holder's lock")
		}

		time.Sleep(5 * time.Millisecond)
	}
}

// New creates an empty database, applies the migrations, and drops it when the test ends.
func New(tb testing.TB) *pgxpool.Pool {
	tb.Helper()

	pool := NewEmpty(tb)
	if err := database.Migrate(tb.Context(), pool); err != nil {
		tb.Fatal(err)
	}

	return pool
}

// NewEmpty creates an empty database without migrations and drops it when the test ends.
func NewEmpty(tb testing.TB) *pgxpool.Pool {
	tb.Helper()

	serverURL := os.Getenv(envVar)
	if serverURL == "" {
		if os.Getenv("CI") != "" {
			tb.Fatalf("%s must be set in CI", envVar)
		}

		tb.Skipf("%s is not set; run `npm run db:up --workspace @lambda/api`", envVar)
	}

	ctx := tb.Context()

	admin, err := pgx.Connect(ctx, serverURL)
	if err != nil {
		tb.Fatalf("connect to %s: %v", envVar, err)
	}

	name := "lambda_test_" + randomSuffix(tb)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		_ = admin.Close(context.Background())

		tb.Fatalf("create test database: %v", err)
	}

	tb.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		defer func() { _ = admin.Close(ctx) }()

		if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			tb.Errorf("drop test database: %v", err)
		}
	})

	databaseURL, err := url.Parse(serverURL)
	if err != nil {
		tb.Fatalf("parse %s: %v", envVar, err)
	}

	databaseURL.Path = "/" + name

	pool, err := database.Open(ctx, databaseURL.String(), config.DatabasePool{})
	if err != nil {
		tb.Fatal(err)
	}

	tb.Cleanup(pool.Close)

	return pool
}

func randomSuffix(tb testing.TB) string {
	tb.Helper()

	bytes := make([]byte, 6)
	if _, err := rand.Read(bytes); err != nil {
		tb.Fatal(err)
	}

	return hex.EncodeToString(bytes)
}
