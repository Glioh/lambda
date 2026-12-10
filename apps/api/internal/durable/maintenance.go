package durable

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

// MaintenanceQueue is the task-queue suffix for scheduled cleanup and reconciliation jobs.
const MaintenanceQueue = "maintenance"

const (
	maintenanceWorkflow  = "maintenance.v1"
	maintenanceActivity  = "maintenance.v1."
	maintenanceHeartbeat = 30 * time.Second
)

var jobName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)

// Job is one owner maintenance operation (a sweep or reconciliation pass) that Temporal schedules
// instead of an in-process loop. Run must be idempotent and bounded: a retry after a lost
// acknowledgement simply runs another pass.
type Job struct {
	Name    string
	Every   time.Duration
	Timeout time.Duration
	Run     func(ctx context.Context) error
}

func (j Job) validate() error {
	if !jobName.MatchString(j.Name) || j.Every < time.Second || j.Timeout < time.Second || j.Run == nil {
		return fmt.Errorf("invalid maintenance job %q", j.Name)
	}

	return nil
}

// MaintenanceWorkflow runs one job pass as an activity. Its inputs are the job name and timeout.
func MaintenanceWorkflow(ctx workflow.Context, name string, timeout time.Duration) error {
	if !jobName.MatchString(name) || timeout < time.Second {
		return temporal.NewNonRetryableApplicationError(ClassInvalid, ClassInvalid, nil)
	}

	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: timeout,
		HeartbeatTimeout:    2 * maintenanceHeartbeat,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval: 30 * time.Second, BackoffCoefficient: 2, MaximumAttempts: 3,
		},
	})

	return workflow.ExecuteActivity(ctx, maintenanceActivity+name).Get(ctx, nil)
}

// runJob adapts a Job to an activity: it heartbeats while the owner runs so a crashed worker is
// detected within the heartbeat timeout, and it reports only a class to history.
func runJob(job Job) func(context.Context) error {
	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, job.Timeout)
		defer cancel()

		done := make(chan error, 1)

		go func() { done <- job.Run(ctx) }()

		ticker := time.NewTicker(maintenanceHeartbeat / 3)
		defer ticker.Stop()

		for {
			select {
			case err := <-done:
				return sanitize(ctx, err)
			case <-ticker.C:
				activity.RecordHeartbeat(ctx)
			}
		}
	}
}

// EnsureSchedules creates or updates one Temporal Schedule per job (ID maintenance/<name>,
// overlap Skip), so each job has exactly one scheduler. A schedule for a job no longer registered
// is left untouched; operators delete it explicitly.
func (c *Client) EnsureSchedules(ctx context.Context, jobs []Job) error {
	for _, job := range jobs {
		if err := job.validate(); err != nil {
			return err
		}

		id := "maintenance/" + job.Name
		spec := client.ScheduleSpec{Intervals: []client.ScheduleIntervalSpec{{Every: job.Every}}}
		action := &client.ScheduleWorkflowAction{
			ID: id, Workflow: maintenanceWorkflow, Args: []any{job.Name, job.Timeout},
			TaskQueue: c.queue(MaintenanceQueue), WorkflowRunTimeout: job.Timeout + time.Minute,
		}

		_, err := c.c.ScheduleClient().Create(ctx, client.ScheduleOptions{
			ID: id, Spec: spec, Action: action, Overlap: enums.SCHEDULE_OVERLAP_POLICY_SKIP,
			CatchupWindow: job.Every, TriggerImmediately: true,
		})
		if err == nil {
			continue
		}

		if !errors.Is(err, temporal.ErrScheduleAlreadyRunning) {
			return fmt.Errorf("create schedule %s: %w", id, err)
		}

		err = c.c.ScheduleClient().GetHandle(ctx, id).Update(ctx, client.ScheduleUpdateOptions{
			DoUpdate: func(in client.ScheduleUpdateInput) (*client.ScheduleUpdate, error) {
				in.Description.Schedule.Spec = &spec
				in.Description.Schedule.Action = action
				in.Description.Schedule.Policy.Overlap = enums.SCHEDULE_OVERLAP_POLICY_SKIP

				return &client.ScheduleUpdate{Schedule: &in.Description.Schedule}, nil
			},
		})
		if err != nil {
			return fmt.Errorf("update schedule %s: %w", id, err)
		}
	}

	return nil
}
