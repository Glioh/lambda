package durable_test

import (
	"os"
	"slices"
	"testing"
	"time"
)

// Exercise the database projection at the HTTP observer cadence with no worker
// advancing the runs. This excludes socket overhead and authentication.
func TestQuietObserverPressure(t *testing.T) {
	if os.Getenv("RUN_QUIET_OBSERVERS") != "1" {
		t.Skip("set RUN_QUIET_OBSERVERS=1 with disposable PostgreSQL and Temporal")
	}

	e := newEnv(t)

	const lanes = 50

	const rounds = 60

	start := make(chan struct{})

	results := make(chan []time.Duration, lanes)
	for range lanes {
		owner, run := e.prepared(t, "quiet", "one")

		go func() {
			var samples []time.Duration
			defer func() { results <- samples }()

			select {
			case <-start:
			case <-t.Context().Done():
				return
			}

			tick := time.NewTicker(500 * time.Millisecond)
			defer tick.Stop()

			for range rounds {
				select {
				case <-tick.C:
				case <-t.Context().Done():
					return
				}

				at := time.Now()

				events, state, err := e.runs.RunEvents(t.Context(), owner, run.ID, 0)
				if err != nil || len(events) != 0 || state.Status != "running" {
					t.Errorf("unexpected observer result: %v, %d, %s", err, len(events), state.Status)
					return
				}

				samples = append(samples, time.Since(at))
			}
		}()
	}

	before := e.pool.Stat()
	at := time.Now()

	close(start)

	var samples []time.Duration
	for range lanes {
		samples = append(samples, (<-results)...)
	}

	after := e.pool.Stat()

	if len(samples) != lanes*rounds {
		t.Fatal("missing observer samples")
	}

	slices.Sort(samples)
	t.Logf(
		"polls=%d elapsed=%s p95=%s p99=%s acquisitions=%d empty_wait=%s max_conns=%d",
		len(samples),
		time.Since(at),
		samples[len(samples)*95/100-1],
		samples[len(samples)*99/100-1],
		after.AcquireCount()-before.AcquireCount(),
		after.EmptyAcquireWaitTime()-before.EmptyAcquireWaitTime(),
		after.MaxConns(),
	)
}
