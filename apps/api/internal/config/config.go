package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
)

type Config struct {
	Address     string
	LogLevel    slog.Level
	DatabaseURL string
}

func Load(getenv func(string) string) (Config, error) {
	databaseURL := getenv("DATABASE_URL")
	if databaseURL == "" {
		return Config{}, errors.New("DATABASE_URL is required")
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
	return Config{Address: net.JoinHostPort(host, port), LogLevel: level, DatabaseURL: databaseURL}, nil
}
