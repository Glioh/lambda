package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/Glioh/lambda/apps/api/internal/config"
	"github.com/Glioh/lambda/apps/api/migrations"
)

// Open connects to databaseURL with the given pool budget and verifies the connection. Non-zero
// pool fields override DATABASE_URL's pool_* parameters; zero fields keep pgx's defaults, which
// only tests and one-shot tools rely on.
func Open(ctx context.Context, databaseURL string, budget config.DatabasePool) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database URL: %w", err)
	}

	applyBudget(cfg, budget)

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}

	return pool, nil
}

func applyBudget(cfg *pgxpool.Config, budget config.DatabasePool) {
	if budget.MaxConns > 0 {
		cfg.MaxConns = budget.MaxConns
	}

	if budget.MinConns > 0 {
		cfg.MinConns = budget.MinConns
	}

	if budget.MaxConnLifetime > 0 {
		cfg.MaxConnLifetime = budget.MaxConnLifetime
		cfg.MaxConnLifetimeJitter = budget.MaxConnLifetime / 10
	}

	if budget.MaxConnIdleTime > 0 {
		cfg.MaxConnIdleTime = budget.MaxConnIdleTime
	}

	if budget.HealthCheckPeriod > 0 {
		cfg.HealthCheckPeriod = budget.HealthCheckPeriod
	}
}

// Migrate applies every pending migration.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	provider, err := newProvider(pool)
	if err != nil {
		return err
	}
	defer func() { _ = provider.Close() }()

	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}

	return nil
}

// Reset rolls back every applied migration. Tests use it to prove the Down steps work.
func Reset(ctx context.Context, pool *pgxpool.Pool) error {
	provider, err := newProvider(pool)
	if err != nil {
		return err
	}
	defer func() { _ = provider.Close() }()

	if _, err := provider.DownTo(ctx, 0); err != nil {
		return fmt.Errorf("roll back migrations: %w", err)
	}

	return nil
}

func newProvider(pool *pgxpool.Pool) (*goose.Provider, error) {
	provider, err := goose.NewProvider(
		goose.DialectPostgres,
		stdlib.OpenDBFromPool(pool),
		migrations.FS,
	)
	if err != nil {
		return nil, fmt.Errorf("load migrations: %w", err)
	}

	return provider, nil
}
