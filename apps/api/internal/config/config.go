package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
)

// Config is the API process's runtime configuration. Build it with Load.
type Config struct {
	// Address is the host:port the HTTP server listens on.
	Address  string
	LogLevel slog.Level
	// DatabaseURL is the PostgreSQL connection string.
	DatabaseURL string
	// WorkOSClientID identifies the AuthKit application whose access tokens are accepted.
	WorkOSClientID string
	// WorkOSAPIKey authenticates calls to the WorkOS API (the external_id sync).
	WorkOSAPIKey string
}

// Load reads the configuration from getenv (os.Getenv in production) and validates it.
// DATABASE_URL, WORKOS_CLIENT_ID and WORKOS_API_KEY are required. The address comes from
// API_HOST/API_PORT, falling back to HOST/PORT and then localhost:4000; LOG_LEVEL
// defaults to info.
func Load(getenv func(string) string) (Config, error) {
	databaseURL := getenv("DATABASE_URL")
	if databaseURL == "" {
		return Config{}, errors.New("DATABASE_URL is required")
	}

	workosClientID := getenv("WORKOS_CLIENT_ID")
	if workosClientID == "" {
		return Config{}, errors.New("WORKOS_CLIENT_ID is required")
	}

	workosAPIKey := getenv("WORKOS_API_KEY")
	if workosAPIKey == "" {
		return Config{}, errors.New("WORKOS_API_KEY is required")
	}

	host := getenv("API_HOST")
	if host == "" {
		host = getenv("HOST")
	}

	if host == "" {
		host = "localhost"
	}

	port := getenv("API_PORT")
	if port == "" {
		port = getenv("PORT")
	}

	if port == "" {
		port = "4000"
	}

	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return Config{}, fmt.Errorf("invalid API port: %q", port)
	}

	level := slog.LevelInfo
	if value := getenv("LOG_LEVEL"); value != "" {
		if err := level.UnmarshalText([]byte(value)); err != nil {
			return Config{}, fmt.Errorf("invalid LOG_LEVEL: %w", err)
		}
	}

	return Config{
		Address:        net.JoinHostPort(host, port),
		LogLevel:       level,
		DatabaseURL:    databaseURL,
		WorkOSClientID: workosClientID,
		WorkOSAPIKey:   workosAPIKey,
	}, nil
}
