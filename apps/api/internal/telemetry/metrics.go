package telemetry

import (
	"encoding/json"
	"io"
	"time"
)

// Metric names are private constants at call sites. Never pass arbitrary event
// fields through the scoped request logger into an embedded metric document.
type metric struct {
	name  string
	value float64
	unit  string
}

type emitter struct {
	environment string
	output      io.Writer
}

var cloud emitter //nolint:gochecknoglobals // One process sink configured before the first request or worker.

// ConfigureMetrics runs once during process startup, before starting workers.
func ConfigureMetrics(environment string, output io.Writer) {
	cloud = emitter{environment: environment, output: output}
}

func (e emitter) emit(samples ...metric) {
	if e.environment != "staging" && e.environment != "production" {
		return
	}

	doc := map[string]any{"Environment": e.environment}
	definitions := make([]map[string]string, 0, len(samples))

	for _, m := range samples {
		definitions = append(definitions, map[string]string{"Name": m.name, "Unit": m.unit})
		doc[m.name] = max(0, m.value)
	}

	doc["_aws"] = map[string]any{
		"Timestamp": time.Now().UnixMilli(),
		"CloudWatchMetrics": []any{map[string]any{
			"Namespace":  "Lambda/Harness",
			"Dimensions": [][]string{{"Environment"}},
			"Metrics":    definitions,
		}},
	}

	// Metrics are best effort. Logging must never affect a committed operation.
	_ = json.NewEncoder(e.output).Encode(doc)
}

func count(name string, n int64) metric { return metric{name, float64(n), "Count"} }
func ms(name string, d time.Duration) metric {
	return metric{name, float64(d) / float64(time.Millisecond), "Milliseconds"}
}

// RunFinished is emitted after a new terminal transition commits.
func RunFinished(status, reason string, elapsed time.Duration) {
	outcome := "Incomplete"

	switch status {
	case "succeeded":
		outcome = "Succeeded"
	case "failed":
		outcome = "Failed"
	case "cancelled":
		outcome = "Cancelled"
	case "budget_exhausted":
		outcome = "BudgetExhausted"
	case "superseded":
		outcome = "Superseded"
	}

	samples := []metric{count("Runs", 1), count(outcome, 1), ms("RunDuration", elapsed)}
	if reason == "provider_error" {
		samples = append(samples, count("ProviderFailures", 1))
	}

	cloud.emit(samples...)
}

// Invocation records provider attempts, including failures and unmetered usage.
func Invocation(elapsed time.Duration, failed bool, tools int, input, output int64, inputKnown, outputKnown bool) {
	samples := []metric{count("Invocations", 1), ms("ModelDuration", elapsed), count("ToolRequests", int64(tools))}
	if failed {
		samples = append(samples, count("InvocationErrors", 1))
	}

	if inputKnown {
		samples = append(samples, count("InputTokens", input))
	}

	if outputKnown {
		samples = append(samples, count("OutputTokens", output))
	}

	if !inputKnown || !outputKnown {
		samples = append(samples, count("IncompleteUsage", 1))
	}

	cloud.emit(samples...)
}

// Tool measures dispatch attempts, not external effects.
func Tool(elapsed time.Duration, failed bool) {
	samples := []metric{count("ToolDispatches", 1), ms("ToolDuration", elapsed)}
	if failed {
		samples = append(samples, count("ToolErrors", 1))
	}

	cloud.emit(samples...)
}

// Approval counts a committed approval decision.
func Approval(approved bool) {
	if approved {
		cloud.emit(count("Approved", 1))
		return
	}

	cloud.emit(count("Denied", 1))
}

// Activity measures individual attempts. Only initial attempts measure queue delay.
func Activity(queue, elapsed time.Duration, retry, failed bool) {
	samples := []metric{count("Activities", 1), ms("ActivityDuration", elapsed)}
	if retry {
		samples = append(samples, count("ActivityRetries", 1))
	} else {
		samples = append(samples, ms("QueueDelay", queue))
	}

	if failed {
		samples = append(samples, count("ActivityErrors", 1))
	}

	cloud.emit(samples...)
}

// FirstToken measures time to the first nonempty token accepted by the stream.
func FirstToken(elapsed time.Duration) { cloud.emit(ms("FirstToken", elapsed)) }

// Throttled counts provider HTTP 429 responses.
func Throttled() { cloud.emit(count("Throttles", 1)) }

// ChatFinished records delivery outcomes including incomplete streams.
func ChatFinished(elapsed time.Duration, interrupted bool) {
	samples := []metric{count("ChatStreams", 1), ms("ChatDuration", elapsed)}
	if interrupted {
		samples = append(samples, count("Interruptions", 1))
	}

	cloud.emit(samples...)
}

// Enabled reports whether the process publishes metrics.
func Enabled() bool { return cloud.environment == "staging" || cloud.environment == "production" }

// Start distinguishes fresh starts from idempotent replays.
func Start(replay bool) {
	if replay {
		cloud.emit(count("ReplayedStarts", 1))
		return
	}

	cloud.emit(count("Starts", 1))
}

// Backlog samples estimated agent workflow and activity depths.
func Backlog(workflows, activities int64) {
	cloud.emit(count("WorkflowBacklog", workflows), count("ActivityBacklog", activities))
}

// QueueUnavailable records missing queue statistics separately from empty queues.
func QueueUnavailable() { cloud.emit(count("QueueSampleErrors", 1)) }
