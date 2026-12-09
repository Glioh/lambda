package ai_test

import (
	"embed"
	"encoding/json"
	"testing"
)

//go:embed testdata/agent-contract-v1/*.json
var agentContractFixtures embed.FS

func TestAgentContractV1Fixtures(t *testing.T) {
	for _, name := range []string{
		"testdata/agent-contract-v1/normalized.json",
		"testdata/agent-contract-v1/openai-wire.json",
		"testdata/agent-contract-v1/anthropic-wire.json",
	} {
		data, err := agentContractFixtures.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}

		var fixture map[string]json.RawMessage

		if err := json.Unmarshal(data, &fixture); err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		if len(fixture) == 0 {
			t.Errorf("%s: empty fixture", name)
		}
	}

	var normalized struct {
		SchemaVersion string `json:"schema_version"`
		Cases         []struct {
			ID       string `json:"id"`
			Dispatch bool   `json:"dispatch"`
			Calls    []struct {
				ID       string `json:"id"`
				Complete *bool  `json:"complete"`
			} `json:"calls"`
			Results []string `json:"results"`
			Race    []string `json:"race"`
			Winner  string   `json:"winner"`
			Publish *bool    `json:"publish"`
		} `json:"cases"`
	}

	data, err := agentContractFixtures.ReadFile("testdata/agent-contract-v1/normalized.json")
	if err != nil {
		t.Fatal(err)
	}

	if err := json.Unmarshal(data, &normalized); err != nil {
		t.Fatal(err)
	}

	if normalized.SchemaVersion != "agent-inference-contract-v1" {
		t.Fatalf("unexpected fixture version %q", normalized.SchemaVersion)
	}

	seen := make(map[string]bool, len(normalized.Cases))

	for _, testCase := range normalized.Cases {
		if testCase.ID == "" || seen[testCase.ID] {
			t.Errorf("empty or duplicate normalized case id %q", testCase.ID)
		}

		seen[testCase.ID] = true

		if testCase.ID == "partial-call" || testCase.ID == "malformed-call" || testCase.ID == "wrong-pairing" {
			if testCase.Dispatch {
				t.Errorf("unsafe fixture %q permits dispatch", testCase.ID)
			}
		}

		if testCase.ID == "complete-parallel" && !pairedCalls(testCase.Calls, testCase.Results) {
			t.Errorf("parallel fixture has incomplete or mismatched result pairing")
		}

		if testCase.Winner != "" {
			wantPublish := testCase.Winner == "complete"
			if len(testCase.Race) != 2 || testCase.Race[0] != testCase.Winner || testCase.Publish == nil ||
				*testCase.Publish != wantPublish {
				t.Errorf("race fixture %q has inconsistent terminal winner", testCase.ID)
			}
		}
	}

	for _, id := range []string{"complete-single", "complete-parallel", "partial-call", "malformed-call", "wrong-pairing", "usage-absent", "continuation-unverified", "cancel-wins-race", "complete-wins-race"} {
		if !seen[id] {
			t.Errorf("missing normalized case %q", id)
		}
	}
}

func pairedCalls(calls []struct {
	ID       string `json:"id"`
	Complete *bool  `json:"complete"`
}, results []string,
) bool {
	if len(calls) != 2 || len(results) != 2 {
		return false
	}

	return calls[0].ID != "" && calls[0].ID != calls[1].ID &&
		(calls[0].Complete == nil || *calls[0].Complete) &&
		(calls[1].Complete == nil || *calls[1].Complete) &&
		results[0] == calls[0].ID && results[1] == calls[1].ID
}
