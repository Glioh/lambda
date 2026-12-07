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
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/config"
	"github.com/Glioh/lambda/apps/api/internal/database"
	"github.com/Glioh/lambda/apps/api/internal/httpapi"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

func main() {
	var level slog.LevelVar

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: &level}))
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
	credits := usage.NewService(pool)
	projects := project.NewService(pool)
	server := httpapi.NewServer(httpapi.Dependencies{
		Authenticator: verifier,
		Users:         user.NewService(pool, directory, logger),
		Usage:         credits,
		Projects:      projects,
		Chats:         chat.NewService(pool, projects, credits),
		Logger:        logger,
	})

	listener, err := net.Listen("tcp", cfg.Address)
	if err != nil {
		return err
	}

	handler, _ := server.Routes()

	return httpapi.Serve(ctx, listener, handler, logger)
}
