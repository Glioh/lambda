package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"time"
)

// Config is the API process's runtime configuration. Build it with Load.
type Config struct {
	R2                      R2
	E2B                     E2B
	Secrets                 Secrets
	TitleModel              string
	ChatTimeout             time.Duration
	VisionTimeout           time.Duration
	OpenAIKey               string
	OpenAIBaseURL           string
	ChatModel               string
	Address                 string
	LogLevel                slog.Level
	DatabaseURL             string
	DatabasePools           DatabasePools
	WorkOSClientID          string
	OwnerID                 string
	WorkOSAPIKey            string
	AgentEngineeringUsers   []string
	AgentDisabled           bool
	AgentToolsDisabled      bool
	AgentConnectorsDisabled bool
	AgentCodeDisabled       bool
	AgentSandboxDisabled    bool
	AgentBlockedTools       []string
	AgentDurableEnabled     bool
	AgentDurableModel       DurableModel
	Temporal                Temporal
}

// Load reads the configuration from getenv (os.Getenv in production) and validates it.
// DATABASE_URL, WORKOS_CLIENT_ID and WORKOS_API_KEY are required. The address comes from
// API_HOST/API_PORT, falling back to HOST/PORT and then localhost:4000; LOG_LEVEL
// defaults to info.
//
//nolint:gocognit // Keep ordered environment validation and explicit defaults in one place.
func Load(getenv func(string) string) (Config, error) {
	temporal, err := LoadTemporal(getenv)
	if err != nil {
		return Config{}, err
	}

	// Durable runs need the workflow engine; without it the flag fails closed (ADR 0017).
	durableEnabled := denyFlag(getenv, "AGENT_DURABLE_ENABLED", false)
	if durableEnabled && !temporal.Enabled() {
		return Config{}, errors.New("AGENT_DURABLE_ENABLED requires TEMPORAL_ADDRESS")
	}

	durableModel, err := LoadDurableModel(getenv, durableEnabled)
	if err != nil {
		return Config{}, err
	}

	databaseURL := getenv("DATABASE_URL")
	if databaseURL == "" {
		return Config{}, errors.New("DATABASE_URL is required")
	}

	pools, err := LoadDatabasePools(getenv)
	if err != nil {
		return Config{}, err
	}

	if getenv("LAMBDA_PRIVATE_STAGING") == "1" && getenv("LAMBDA_OWNER_ID") == "" {
		return Config{}, errors.New("private staging requires LAMBDA_OWNER_ID")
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

	baseURL := getenv("OPENAI_BASE_URL")
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}

	model := getenv("CHAT_MODEL")
	if model == "" {
		model = "gpt-4o-mini"
	}

	timeout, err := duration(getenv, "CHAT_TIMEOUT_MS", 45000)
	if err != nil {
		return Config{}, err
	}

	visionTimeout, err := duration(getenv, "CHAT_VISION_TIMEOUT_MS", 90000)
	if err != nil {
		return Config{}, err
	}

	titleModel := getenv("TITLE_MODEL")
	if titleModel == "" {
		titleModel = model
	}

	r2, err := LoadR2(getenv)
	if err != nil {
		return Config{}, err
	}

	e2b, err := LoadE2B(getenv)
	if err != nil {
		return Config{}, err
	}

	secrets, err := LoadSecrets(getenv)
	if err != nil {
		return Config{}, err
	}

	agentEngineeringUsers := engineeringUsers(getenv("AGENT_ENGINEERING_USERS"))

	return Config{
		AgentDisabled:           denyFlag(getenv, "AGENT_DISABLED", false),
		AgentToolsDisabled:      denyFlag(getenv, "AGENT_TOOLS_DISABLED", false),
		AgentConnectorsDisabled: denyFlag(getenv, "AGENT_CONNECTORS_DISABLED", false),
		AgentCodeDisabled:       denyFlag(getenv, "AGENT_CODE_DISABLED", true),
		AgentSandboxDisabled:    denyFlag(getenv, "AGENT_SANDBOX_DISABLED", true),
		AgentBlockedTools:       engineeringUsers(getenv("AGENT_BLOCKED_TOOLS")),
		AgentDurableEnabled:     durableEnabled,
		AgentDurableModel:       durableModel,
		Temporal:                temporal,
		R2:                      r2,
		E2B:                     e2b,
		Secrets:                 secrets,
		TitleModel:              titleModel,
		ChatTimeout:             timeout,
		VisionTimeout:           visionTimeout,
		OpenAIKey:               getenv("OPENAI_API_KEY"),
		OpenAIBaseURL:           baseURL,
		ChatModel:               model,
		Address:                 net.JoinHostPort(host, port),
		LogLevel:                level,
		DatabaseURL:             databaseURL,
		DatabasePools:           pools,
		WorkOSClientID:          workosClientID,
		OwnerID:                 getenv("LAMBDA_OWNER_ID"),
		WorkOSAPIKey:            workosAPIKey,
		AgentEngineeringUsers:   agentEngineeringUsers,
	}, nil
}

func engineeringUsers(value string) []string {
	var users []string

	for id := range strings.SplitSeq(value, ",") {
		if id = strings.TrimSpace(id); id != "" {
			users = append(users, id)
		}
	}

	return users
}

func duration(getenv func(string) string, name string, fallback int) (time.Duration, error) {
	value := getenv(name)
	if value == "" {
		return time.Duration(fallback) * time.Millisecond, nil
	}

	n, err := strconv.Atoi(value)
	if err != nil || n <= 0 || n > 600000 {
		return 0, fmt.Errorf("%s must be between 1 and 600000 milliseconds", name)
	}

	return time.Duration(n) * time.Millisecond, nil
}

func denyFlag(getenv func(string) string, name string, fallback bool) bool {
	value := getenv(name)
	if value == "" {
		return fallback
	}

	return value != "false"
}
