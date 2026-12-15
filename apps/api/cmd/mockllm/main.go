// Command mockllm serves the OpenAI-compatible mock LLM for benchmarks. Clients use
// http://localhost:$MOCK_LLM_PORT/v1 as their OpenAI base URL.
//
// Environment (defaults in brackets): MOCK_LLM_HOST [localhost], MOCK_LLM_PORT [4200], MOCK_TTFT_MS [300],
// MOCK_TTFT_JITTER_MS [100], MOCK_ITL_MS [20], MOCK_ITL_JITTER_MS [8],
// MOCK_TOKENS_MIN [80], MOCK_TOKENS_MAX [320], MOCK_ERROR_RATE [0].
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/ai/mockllm"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	if err := run(logger); err != nil {
		logger.Error("mock LLM failed", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	env := environment{}
	port := env.int("MOCK_LLM_PORT", 4200)
	config := mockllm.Config{
		TTFT:       env.milliseconds("MOCK_TTFT_MS", 300),
		TTFTJitter: env.milliseconds("MOCK_TTFT_JITTER_MS", 100),
		ITL:        env.milliseconds("MOCK_ITL_MS", 20),
		ITLJitter:  env.milliseconds("MOCK_ITL_JITTER_MS", 8),
		TokensMin:  env.int("MOCK_TOKENS_MIN", 80),
		TokensMax:  env.int("MOCK_TOKENS_MAX", 320),
		ErrorRate:  env.float("MOCK_ERROR_RATE", 0),
	}

	if err := errors.Join(env.errs...); err != nil {
		return err
	}

	if config.TokensMin < 0 || config.TokensMax < config.TokensMin {
		return fmt.Errorf("invalid token range [%d, %d]", config.TokensMin, config.TokensMax)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	host := os.Getenv("MOCK_LLM_HOST")
	if host == "" {
		host = "localhost"
	}

	listener, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return err
	}

	srv := &http.Server{Handler: mockllm.New(config), ReadHeaderTimeout: 5 * time.Second}
	served := make(chan error, 1)

	go func() { served <- srv.Serve(listener) }()

	logger.InfoContext(ctx, "mock LLM listening", "address", listener.Addr().String())

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	return errors.Join(srv.Shutdown(shutdownCtx), ignoreClosed(<-served))
}

func ignoreClosed(err error) error {
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}

	return err
}

// environment reads numeric settings, collecting every invalid one.
type environment struct {
	errs []error
}

func (e *environment) int(name string, fallback int) int {
	return parse(e, name, fallback, strconv.Atoi)
}

func (e *environment) float(name string, fallback float64) float64 {
	return parse(e, name, fallback, func(value string) (float64, error) {
		return strconv.ParseFloat(value, 64)
	})
}

func (e *environment) milliseconds(name string, fallback int) time.Duration {
	return time.Duration(e.int(name, fallback)) * time.Millisecond
}

func parse[T any](e *environment, name string, fallback T, convert func(string) (T, error)) T {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}

	parsed, err := convert(value)
	if err != nil {
		e.errs = append(e.errs, fmt.Errorf("invalid %s: %q", name, value))
	}

	return parsed
}
