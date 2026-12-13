// Command secretsrotate re-wraps every stored secret DEK under SECRETS_ACTIVE_KEK (ADR 0018).
// Run it after adding a new KEK to SECRETS_KEK_RING and making it active; remove a retired KEK
// from the ring only after a run reports remaining=0. It is safe to run while the API serves.
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/Glioh/lambda/apps/api/internal/config"
	"github.com/Glioh/lambda/apps/api/internal/database"
	"github.com/Glioh/lambda/apps/api/internal/secrets"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("Secret rotation failed", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		return errors.New("DATABASE_URL is not set")
	}

	cfg, err := config.LoadSecrets(os.Getenv)
	if err != nil {
		return err
	}

	if !cfg.Enabled() {
		return errors.New("SECRETS_KEK_RING is not set")
	}

	ring, err := secrets.NewKeyring(cfg.ActiveKEK, cfg.KEKs)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := database.Open(ctx, databaseURL, config.DatabasePool{MaxConns: 2})
	if err != nil {
		return err
	}
	defer pool.Close()

	report, err := secrets.NewService(pool, ring, logger).Rotate(ctx, 100)
	if err != nil {
		return err
	}

	logger.InfoContext(ctx, "Secrets rotated", "active_kek", ring.Active(), "rewrapped", report.Rewrapped,
		"skipped", report.Skipped, "remaining", report.Remaining)

	if report.Remaining > 0 {
		return errors.New("envelopes remain under retired KEKs; keep them in the ring")
	}

	return nil
}
