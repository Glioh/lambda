// Command api is the composition root: it loads configuration, builds infrastructure and
// services, wires them into the HTTP server, and owns startup and shutdown.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/Glioh/lambda/apps/api/internal/auth/workos"
	"github.com/Glioh/lambda/apps/api/internal/config"
	"github.com/Glioh/lambda/apps/api/internal/database"
	"github.com/Glioh/lambda/apps/api/internal/httpapi"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

func main() {
	// level starts at info so configuration errors are logged; run applies LOG_LEVEL.
	var level slog.LevelVar

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: &level}))
	// Libraries that log through the default logger or package log share this output.
	slog.SetDefault(logger)

	if err := run(logger, &level); err != nil {
		logger.Error("API server failed", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger, level *slog.LevelVar) error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}

	level.Set(cfg.LogLevel)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	verifier, err := workos.NewVerifier(ctx, cfg.WorkOSClientID, workos.BaseURL, logger)
	if err != nil {
		return err
	}

	directory := workos.NewDirectory(cfg.WorkOSAPIKey, workos.BaseURL)
	server := httpapi.NewServer(httpapi.Dependencies{
		Authenticator: verifier,
		Users:         user.NewService(pool, directory, logger),
		Usage:         usage.NewService(pool),
		Logger:        logger,
	})

	listener, err := net.Listen("tcp", cfg.Address)
	if err != nil {
		return err
	}

	handler, _ := server.Routes()

	return httpapi.Serve(ctx, listener, handler, logger)
}
