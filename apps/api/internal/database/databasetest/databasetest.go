// Package databasetest gives each test its own migrated PostgreSQL database.
//
// Tests need TEST_DATABASE_URL pointing at a server where the user may create
// databases (`npm run db:up --workspace @lambda/api` starts one). Without it the
// tests are skipped locally and fail in CI.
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

	"github.com/Glioh/lambda/apps/api/internal/database"
)

const envVar = "TEST_DATABASE_URL"

// New creates an empty database, applies the migrations, and drops it when the test ends.
func New(t testing.TB) *pgxpool.Pool {
	t.Helper()
	pool := NewEmpty(t)
	if err := database.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

// NewEmpty creates an empty database without migrations and drops it when the test ends.
func NewEmpty(t testing.TB) *pgxpool.Pool {
	t.Helper()
	serverURL := os.Getenv(envVar)
	if serverURL == "" {
		if os.Getenv("CI") != "" {
			t.Fatalf("%s must be set in CI", envVar)
		}
		t.Skipf("%s is not set; run `npm run db:up --workspace @lambda/api`", envVar)
	}
	ctx := t.Context()
	admin, err := pgx.Connect(ctx, serverURL)
	if err != nil {
		t.Fatalf("connect to %s: %v", envVar, err)
	}
	name := "lambda_test_" + randomSuffix(t)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		_ = admin.Close(context.Background())
		t.Fatalf("create test database: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		defer func() { _ = admin.Close(ctx) }()
		if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop test database: %v", err)
		}
	})
	databaseURL, err := url.Parse(serverURL)
	if err != nil {
		t.Fatalf("parse %s: %v", envVar, err)
	}
	databaseURL.Path = "/" + name
	pool, err := database.Open(ctx, databaseURL.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func randomSuffix(t testing.TB) string {
	bytes := make([]byte, 6)
	if _, err := rand.Read(bytes); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(bytes)
}
