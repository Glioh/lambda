package durable

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/Glioh/lambda/apps/api/internal/telemetry"
)

// WorkerOptions bounds one process's share of the queues. Zero values take conservative defaults.
type WorkerOptions struct {
	// MaxActivities caps concurrently executing activities per queue (default 16).
	MaxActivities int
	// MaxWorkflowTasks caps concurrently executing workflow tasks per queue (default 8).
	MaxWorkflowTasks int
	// StopTimeout is how long in-flight activities may finish after Stop (default 25 s).
	StopTimeout time.Duration
}

// workerStopTimeout lets in-flight activities finish within a typical 30 s termination grace.
const workerStopTimeout = 25 * time.Second

// RunWorkers polls the maintenance queue (when jobs are given) and the agent queue (when an
// agent registration is given) until ctx is done, then stops them, letting in-flight activities
// finish within StopTimeout. Unfinished activities lose their heartbeat and Temporal retries them
// on another worker.
func (c *Client) RunWorkers(ctx context.Context, opts WorkerOptions, jobs []Job, agent *AgentActivities) error {
	if len(jobs) == 0 && agent == nil {
		return errors.New("durable worker has nothing to run")
	}

	if opts.MaxActivities <= 0 {
		opts.MaxActivities = 16
	}

	if opts.MaxWorkflowTasks <= 0 {
		opts.MaxWorkflowTasks = 8
	}

	if opts.StopTimeout <= 0 {
		opts.StopTimeout = workerStopTimeout
	}

	wopts := worker.Options{
		MaxConcurrentActivityExecutionSize:     opts.MaxActivities,
		MaxConcurrentWorkflowTaskExecutionSize: opts.MaxWorkflowTasks,
		WorkerStopTimeout:                      opts.StopTimeout,
	}

	var workers []worker.Worker

	if len(jobs) > 0 {
		w := worker.New(c.c, c.queue(MaintenanceQueue), wopts)
		w.RegisterWorkflowWithOptions(MaintenanceWorkflow, workflow.RegisterOptions{Name: maintenanceWorkflow})

		for _, job := range jobs {
			if err := job.validate(); err != nil {
				return err
			}

			w.RegisterActivityWithOptions(runJob(job), activity.RegisterOptions{Name: maintenanceActivity + job.Name})
		}

		workers = append(workers, w)
	}

	if agent != nil {
		w := worker.New(c.c, c.queue(AgentQueue), wopts)
		agent.register(w)

		workers = append(workers, w)
	}

	started := make([]worker.Worker, 0, len(workers))

	defer func() {
		for _, w := range started {
			w.Stop()
		}
	}()

	for _, w := range workers {
		if err := w.Start(); err != nil {
			return fmt.Errorf("start durable worker: %w", err)
		}

		started = append(started, w)
	}

	if agent != nil && telemetry.Enabled() {
		c.monitorBacklog(ctx)
	} else {
		<-ctx.Done()
	}

	return nil
}
