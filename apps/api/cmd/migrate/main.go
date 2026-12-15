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
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("Migration failed", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		return errors.New("DATABASE_URL is not set")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := database.Open(ctx, databaseURL, config.DatabasePool{MaxConns: 2})
	if err != nil {
		return err
	}
	defer pool.Close()

	if err := database.Migrate(ctx, pool); err != nil {
		return err
	}

	if password, ok := os.LookupEnv("TRIAL_API_PASSWORD"); ok {
		if err := database.ProvisionTrialAPI(ctx, pool, password); err != nil {
			return err
		}
	}

	logger.Info("Database migrated")

	return nil
}
