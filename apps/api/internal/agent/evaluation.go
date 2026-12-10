package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

const (
	evaluationConfig = "evaluation-v1"
	recordsToolName  = "fixture.v1.records"
	recordsSchema    = `{"type":"object","properties":{"seed":{"type":"integer","enum":[1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17,18,19,20]}},"required":["seed"],"additionalProperties":false}`
)

// SetEvaluationTools enables only synthetic benchmark data/configuration before requests.
// Production wiring never calls it; paid evaluation still requires a reviewed manifest.
func (s *Service) SetEvaluationTools(enabled bool) { s.evaluationTools = enabled }

type invocationLimits struct {
	attempts                int16
	inputTokens             int64
	inputBytes, outputBytes int
}

func limitsFor(config string) invocationLimits {
	if config == evaluationConfig || config == publicEvaluationConfig {
		return invocationLimits{4, 16384, 64 << 10, 8 << 10}
	}

	return invocationLimits{maxModelAttempts, maxInputTokens, maxInputTokens, maxOutputTokens}
}

func (s *Service) enabledConfig(config string) bool {
	return s.Available() && (config == "mock-v1" || config == evaluationConfig && s.evaluationTools ||
		config == publicEvaluationConfig && s.publicEvaluationTools || config == WriteConfig && s.writeBackend != nil)
}

type fixtureRecord struct {
	ID       string `json:"id"`
	Group    string `json:"group"`
	Score    int    `json:"score"`
	NextSeed int    `json:"next_seed"`
	Notes    string `json:"notes"`
}

type fixtureRecords struct {
	UserID  uuid.UUID       `json:"user_id"`
	RunID   uuid.UUID       `json:"run_id"`
	Seed    int             `json:"seed"`
	Records []fixtureRecord `json:"records"`
}

func recordsDescriptor() toolDescriptor {
	return toolDescriptor{
		Name:           recordsToolName,
		Version:        "1",
		Description:    "Read a fixed synthetic dataset by seed (1..20). Returns an object with user_id, run_id, seed and a records array of 48 objects; use result.records for array operations. Each record has id, group, score, next_seed and notes. No external data or side effects.",
		InputSchema:    json.RawMessage(recordsSchema),
		SchemaDigest:   schemaDigest([]byte(recordsSchema)),
		OutputContract: "Run-owned deterministic benchmark records v1.",
		Backend:        "native_fixture",
		Capability:     "fixture.records.read",
		Effect:         "read",
		RetryClass:     "safe_read",
		TimeoutMillis:  1000,
		MaxInputBytes:  128,
		MaxOutputBytes: 14 << 10,
	}
}

func parseRecordsSeed(raw []byte) (int, error) {
	var input struct {
		Seed int `json:"seed"`
	}
	if len(raw) > 128 || strictCodeJSON(raw, &input) != nil || input.Seed < 1 || input.Seed > 20 {
		return 0, ErrInvalidRequest
	}

	return input.Seed, nil
}

func recordsValue(scope runScope, seed int) (json.RawMessage, error) {
	result := fixtureRecords{
		UserID:  scope.userID,
		RunID:   scope.runID,
		Seed:    seed,
		Records: make([]fixtureRecord, 0, 48),
	}
	for i := range 48 {
		result.Records = append(
			result.Records,
			fixtureRecord{
				ID:       fmt.Sprintf("s%02d-r%02d", seed, i),
				Group:    []string{"alpha", "beta", "gamma"}[i%3],
				Score:    (i*17 + seed*13) % 101,
				NextSeed: (seed+i*7)%20 + 1,
				Notes:    strings.Repeat(fmt.Sprintf("Synthetic source %02d record %02d research notes. ", seed, i), 3),
			},
		)
	}

	return json.Marshal(result)
}

func dispatchRecords(ctx context.Context, scope runScope, arguments []byte) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	seed, err := parseRecordsSeed(arguments)
	if err != nil {
		return nil, err
	}

	return recordsValue(scope, seed)
}
