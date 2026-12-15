package telemetry_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/telemetry"
)

func TestHarnessMetrics(t *testing.T) {
	var out bytes.Buffer

	t.Cleanup(func() { telemetry.ConfigureMetrics("", nil) })
	telemetry.ConfigureMetrics("untrusted-user", &out)
	telemetry.Start(true)

	if out.Len() != 0 {
		t.Fatal("unexpected opt-in")
	}

	telemetry.ConfigureMetrics("staging", &out)
	telemetry.Start(false)
	telemetry.Start(true)
	telemetry.RunFinished("untrusted-user", "private prompt", time.Second)
	telemetry.Activity(time.Hour, time.Millisecond, true, true)
	telemetry.Invocation(time.Second, false, 2, 100, 50, true, false)
	telemetry.Tool(time.Millisecond, true)
	telemetry.Approval(true)
	telemetry.Backlog(4, 7)
	telemetry.FirstToken(time.Millisecond)
	telemetry.ChatFinished(time.Second, true)
	telemetry.Throttled()

	if strings.Contains(out.String(), "untrusted-user") || strings.Contains(out.String(), "private prompt") {
		t.Fatal("unexpected user data")
	}

	seen := map[string]float64{}

	for line := range bytes.SplitSeq(bytes.TrimSpace(out.Bytes()), []byte("\n")) {
		var doc map[string]any

		if err := json.Unmarshal(line, &doc); err != nil {
			t.Fatal(err)
		}

		var metadata struct {
			AWS struct {
				Timestamp int64
				Metrics   []struct {
					Namespace  string
					Dimensions [][]string
					Metrics    []struct{ Name, Unit string }
				} `json:"CloudWatchMetrics"`
			} `json:"_aws"`
		}

		if err := json.Unmarshal(
			line,
			&metadata,
		); err != nil || metadata.AWS.Timestamp <= 0 ||
			len(metadata.AWS.Metrics) != 1 {
			t.Fatal("invalid embedded document")
		}

		group := metadata.AWS.Metrics[0]
		if group.Namespace != "Lambda/Harness" || len(group.Dimensions) != 1 || len(group.Dimensions[0]) != 1 ||
			group.Dimensions[0][0] != "Environment" ||
			doc["Environment"] != "staging" ||
			len(doc) != 2+len(group.Metrics) {
			t.Fatal("unexpected dimension or log fields")
		}

		for _, m := range group.Metrics {
			v, ok := doc[m.Name].(float64)
			if !ok || v < 0 || (m.Unit != "Count" && m.Unit != "Milliseconds") {
				t.Fatal(m.Name)
			}

			seen[m.Name] = v
		}
	}

	if seen["ActivityRetries"] != 1 || seen["ToolRequests"] != 2 || seen["InputTokens"] != 100 ||
		seen["RunDuration"] != 1000 ||
		seen["ActivityBacklog"] != 7 ||
		seen["Interruptions"] != 1 {
		t.Fatal(seen)
	}

	for _, name := range []string{"QueueDelay", "OutputTokens"} {
		if _, ok := seen[name]; ok {
			t.Fatalf("misleading sample %s", name)
		}
	}
}
