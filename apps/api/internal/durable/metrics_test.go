package durable_test

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/durable"
	"github.com/Glioh/lambda/apps/api/internal/telemetry"
)

func TestWorkflowMetrics(t *testing.T) {
	e := newEnv(t)

	file, err := os.CreateTemp(t.TempDir(), "metrics")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { telemetry.ConfigureMetrics("", nil); _ = file.Close() })
	telemetry.ConfigureMetrics("staging", file)

	const prompt = "private-content-marker"

	u, run := e.prepared(t, prompt, "batch")
	stop := e.worker(
		t,
		durable.WorkerOptions{},
		nil,
		&durable.AgentActivities{Runs: e.runs, ModelFor: agent.ScriptedModelFor},
	)

	if _, err = e.client.StartAgentRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	e.wait(t, run.ID)
	stop()

	if e.status(t, u, run.ID) != "succeeded" {
		t.Fatal("workflow failed")
	}

	// A repeated finalization must not emit another terminal counter.
	if _, err = e.runs.Finalize(t.Context(), u, run.ID, "succeeded", ""); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}

	for _, s := range []string{prompt, u.ID.String(), run.ID.String(), run.ChatID.String()} {
		if bytes.Contains(data, []byte(s)) {
			t.Fatal("content leaked into metrics")
		}
	}

	totals := map[string]float64{}

	for line := range bytes.SplitSeq(bytes.TrimSpace(data), []byte("\n")) {
		var event map[string]any

		if err = json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}

		for name, v := range event {
			if n, ok := v.(float64); ok {
				totals[name] += n
			}
		}
	}

	if totals["Runs"] != 1 || totals["Succeeded"] != 1 || totals["Invocations"] != 2 || totals["ToolDispatches"] != 2 ||
		totals["Activities"] == 0 {
		t.Fatal(totals)
	}

	if _, ok := totals["ActivityBacklog"]; !ok {
		t.Fatal("no queue sample")
	}

	if os.Getenv("PRINT_SYNTHETIC_METRICS") == "1" {
		t.Log(string(data))
	}
}
