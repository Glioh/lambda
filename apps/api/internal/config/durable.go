package config

import (
	"errors"
	"strconv"
	"strings"
)

// DurableModel configures the live model for durable agent runs (ADR 0017 amendment
// 2026-12-12). It is paid, so it is only valid with a rate card: durable runs are then quoted,
// reserved and settled under AH5 billing. An empty Model keeps durable runs on the scripted mock.
type DurableModel struct {
	Model       string
	RateVersion string
	// Rates are micro-USD per million input, cached input and output tokens, and per sandbox
	// second, in that order.
	InputPerMillion, CachedPerMillion, OutputPerMillion, SandboxPerSecond int64
}

// Enabled reports whether a live durable model is configured.
func (d DurableModel) Enabled() bool { return d.Model != "" }

// LoadDurableModel reads AGENT_DURABLE_MODEL, AGENT_DURABLE_RATE_VERSION and
// AGENT_DURABLE_RATES ("input,cached,output,sandbox"). A model without a complete rate card, or
// without durable mode and an OpenAI key, fails closed.
func LoadDurableModel(getenv func(string) string, durableEnabled bool) (DurableModel, error) {
	model := strings.TrimSpace(getenv("AGENT_DURABLE_MODEL"))
	if model == "" {
		return DurableModel{}, nil
	}

	if !durableEnabled || getenv("OPENAI_API_KEY") == "" {
		return DurableModel{}, errors.New("AGENT_DURABLE_MODEL requires AGENT_DURABLE_ENABLED and OPENAI_API_KEY")
	}

	version := strings.TrimSpace(getenv("AGENT_DURABLE_RATE_VERSION"))
	parts := strings.Split(getenv("AGENT_DURABLE_RATES"), ",")

	if version == "" || len(version) > 128 || len(parts) != 4 {
		return DurableModel{}, errors.New(
			"AGENT_DURABLE_MODEL requires AGENT_DURABLE_RATE_VERSION and AGENT_DURABLE_RATES",
		)
	}

	rates := make([]int64, len(parts))

	for i, part := range parts {
		n, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || n < 0 || n > 1_000_000_000 {
			return DurableModel{}, errors.New("AGENT_DURABLE_RATES must be four non-negative integers")
		}

		rates[i] = n
	}

	if rates[1] > rates[0] || rates[3] > 1_000_000 {
		return DurableModel{}, errors.New("AGENT_DURABLE_RATES: cached input above input, or sandbox rate too high")
	}

	return DurableModel{
		Model: model, RateVersion: version,
		InputPerMillion: rates[0], CachedPerMillion: rates[1], OutputPerMillion: rates[2], SandboxPerSecond: rates[3],
	}, nil
}
