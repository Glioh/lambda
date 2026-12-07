package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
)

// Config is the API process's runtime configuration. Build it with Load.
type Config struct {
	Address        string
	LogLevel       slog.Level
	DatabaseURL    string
	WorkOSClientID string
	WorkOSAPIKey   string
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

	if strings.ContainsAny(host, "[]") {
		return Config{}, fmt.Errorf("invalid API host %q: give IPv6 addresses without brackets", host)
	}

	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return Config{}, fmt.Errorf("invalid API port: %q", port)
	}

	port = strconv.FormatUint(n, 10)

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
