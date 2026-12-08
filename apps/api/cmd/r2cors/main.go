// Command r2cors applies the explicitly configured frontend origin allowlist.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/config"
	"github.com/Glioh/lambda/apps/api/internal/storage/s3"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(); err != nil {
		logger.Error("R2 CORS configuration failed", "error", err)
		os.Exit(1)
	}

	logger.Info("R2 CORS configured for explicit frontend origins")
}

func run() error {
	cfg, err := config.LoadR2(os.Getenv)
	if err != nil {
		return err
	}

	if cfg.AccountID == "" {
		return os.ErrInvalid
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	store := s3.New(
		&http.Client{Timeout: 30 * time.Second},
		"https://"+cfg.AccountID+".r2.cloudflarestorage.com",
		cfg.Bucket,
		cfg.AccessKey,
		cfg.SecretKey,
	)

	return store.ConfigureCORS(ctx, cfg.Origins)
}
