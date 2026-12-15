package durable

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/telemetry"
)

// AgentQueue is the task-queue suffix for agent run workflows and their activities.
const AgentQueue = "agent"

const (
	agentWorkflow    = "agent.run.v1"
	activityClaim    = "agent.v1.claim"
	activityStep     = "agent.v1.step"
	activityDispatch = "agent.v1.dispatch"
	activityFinish   = "agent.v1.finish"
	activityCode     = "agent.v1.code"
	activityRelease  = "agent.v1.release"
	activityReserve  = "agent.v1.reserve"
	activitySettle   = "agent.v1.settle"
	// effectsChange versions the workflow's effect activities (ADR 0017 amendment 2026-12-12):
	// 1 adds Code Mode and sandbox release; 2 adds AH5 billing reservation and settlement.
	effectsChange     = "agent-effects"
	effectsVersion    = 2
	agentHeartbeat    = 2 * time.Second
	agentWorkflowSlop = 5 * time.Minute
)

// AgentRunInput is the whole workflow input: an identifier, nothing else.
type AgentRunInput struct {
	RunID string
}

// AgentClaim is the claim activity's history-safe result.
type AgentClaim struct {
	Epoch    int64
	MaxSteps int16
	Deadline time.Time
}

// AgentStep is the step and dispatch activities' history-safe result.
type AgentStep struct {
	Terminal      bool
	Calls         int
	AwaitApproval time.Time
	AwaitCode     bool
}

// ApprovalSignal is the signal that wakes a run waiting for an approval decision. It carries no
// payload: the dispatch activity re-reads the decision from PostgreSQL.
const ApprovalSignal = "approval.v1"

// maxApprovalWaits bounds how often one step can wait for approvals.
const maxApprovalWaits = 4

// maxCodeHandoffs bounds Code Mode hand-offs per step (at most one Code Mode call per run).
const maxCodeHandoffs = 4

// AgentRunWorkflow sequences one durable agent run (ADR 0017). It holds no business state: each
// activity re-reads PostgreSQL, so a replayed or rescheduled workflow converges on the committed
// outcome. The run deadline is a durable timer; cancellation finalizes through an activity.
func AgentRunWorkflow(ctx workflow.Context, in AgentRunInput) error {
	if _, err := uuid.Parse(in.RunID); err != nil {
		return temporal.NewNonRetryableApplicationError(ClassInvalid, ClassInvalid, nil)
	}

	effects := workflow.GetVersion(ctx, effectsChange, workflow.DefaultVersion, effectsVersion)
	err := runAgent(ctx, in, effects)

	if effects >= 1 {
		closeRun(ctx, in.RunID, effects)
	}

	return err
}

// closeRun releases run-scoped resources and settles billing once the run is decided, in a disconnected context so
// it also runs after cancellation. Exhausted retries leave the allocation cleanup_pending for
// the sandbox sweep; they never fail the workflow.
func closeRun(ctx workflow.Context, runID string, effects workflow.Version) {
	ctx, _ = workflow.NewDisconnectedContext(ctx)
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    5 * time.Second,
			BackoffCoefficient: 2,
			MaximumInterval:    5 * time.Minute,
			MaximumAttempts:    10,
		},
	})

	_ = workflow.ExecuteActivity(ctx, activityRelease, runID).Get(ctx, nil)

	// Settlement is derived from committed facts and idempotent; exhausted retries leave the
	// hold pending for agent_billing_reconcile, which waives it at its deadline.
	if effects >= 2 {
		_ = workflow.ExecuteActivity(ctx, activitySettle, runID).Get(ctx, nil)
	}
}

//nolint:gocognit,gocyclo // One linear protocol: claim, steps, approval and code hand-offs, cancellation and deadline.
func runAgent(ctx workflow.Context, in AgentRunInput, effects workflow.Version) error {
	short := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 15 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    time.Second,
			BackoffCoefficient: 2,
			MaximumInterval:    30 * time.Second,
			MaximumAttempts:    20,
			NonRetryableErrorTypes: []string{
				ClassTerminal,
				ClassSuperseded,
				ClassNotFound,
				ClassStaleEpoch,
				ClassInvalid,
			},
		},
	})

	var claim AgentClaim
	if err := workflow.ExecuteActivity(short, activityClaim, in.RunID, workflow.GetInfo(ctx).WorkflowExecution.RunID).
		Get(ctx, &claim); err != nil {
		if stopped(err) {
			return nil
		}

		return finish(ctx, in.RunID, "incomplete", "durable_claim_failed")
	}

	// The confirmed quote becomes the run's hold before any paid work.
	if effects >= 2 {
		var reserved AgentStep
		if err := workflow.ExecuteActivity(short, activityReserve, in.RunID, claim.Epoch).
			Get(ctx, &reserved); err != nil {
			if stopped(err) {
				return nil
			}

			return finish(ctx, in.RunID, "incomplete", "durable_activity_failed")
		} else if reserved.Terminal {
			return nil
		}
	}

	runCtx, cancelRun := workflow.WithCancel(ctx)
	deadlineHit := false

	workflow.Go(ctx, func(g workflow.Context) {
		if workflow.NewTimer(g, claim.Deadline.Sub(workflow.Now(g))).Get(g, nil) == nil {
			deadlineHit = true

			cancelRun()
		}
	})

	work := workflow.WithActivityOptions(runCtx, workflow.ActivityOptions{
		StartToCloseTimeout: 2 * time.Minute,
		HeartbeatTimeout:    4 * agentHeartbeat,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval: 2 * time.Second, BackoffCoefficient: 2, MaximumAttempts: 3,
			NonRetryableErrorTypes: []string{
				ClassTerminal, ClassSuperseded, ClassNotFound, ClassStaleEpoch, ClassInvalid, ClassUnknown,
			},
		},
	})

	approvals := workflow.GetSignalChannel(ctx, ApprovalSignal)

	for step := int16(1); step <= claim.MaxSteps; step++ {
		var out AgentStep

		err := workflow.ExecuteActivity(work, activityStep, in.RunID, claim.Epoch, step).Get(work, &out)
		if err == nil && !out.Terminal && out.Calls > 0 {
			err = workflow.ExecuteActivity(work, activityDispatch, in.RunID, claim.Epoch, step).Get(work, &out)

			err = handOff(runCtx, work, approvals, in.RunID, claim.Epoch, step, effects, &out, err)

			if err == nil && out.AwaitCode {
				return finish(ctx, in.RunID, "incomplete", "durable_activity_failed")
			}

			if err == nil && !out.AwaitApproval.IsZero() {
				return finish(ctx, in.RunID, "incomplete", "approval_wait_exhausted")
			}
		}

		switch {
		case err != nil && runCtx.Err() != nil:
			if deadlineHit {
				return finish(ctx, in.RunID, "failed", "deadline")
			}

			return finish(ctx, in.RunID, "cancelled", "cancelled")
		case err != nil && stopped(err):
			return nil
		case err != nil:
			return finish(ctx, in.RunID, "incomplete", "durable_activity_failed")
		case out.Terminal:
			return nil
		}
	}

	return finish(ctx, in.RunID, "budget_exhausted", "model_invocations")
}

// handOff resumes a dispatch that stopped for an approval or a Code Mode call. Waiting for an
// approval holds no worker slot: the workflow sleeps until a decision signal or the approval's
// expiry, then dispatch re-reads the decision. A Code Mode call runs in its own activity, then
// dispatch continues after it. Both are bounded per step.
func handOff(
	runCtx, work workflow.Context, approvals workflow.ReceiveChannel, runID string, epoch int64, step int16,
	effects workflow.Version, out *AgentStep, err error,
) error {
	for waits, codes := 0, 0; err == nil; {
		switch {
		case !out.AwaitApproval.IsZero() && waits < maxApprovalWaits:
			waits++

			waitForApproval(runCtx, approvals, out.AwaitApproval)

			if runCtx.Err() != nil {
				return runCtx.Err()
			}

			*out = AgentStep{}
			err = workflow.ExecuteActivity(work, activityDispatch, runID, epoch, step).Get(work, out)
		case effects >= 1 && out.AwaitCode && codes < maxCodeHandoffs:
			codes++

			*out = AgentStep{}

			err = workflow.ExecuteActivity(work, activityCode, runID, epoch, step).Get(work, out)
			if err == nil && !out.Terminal {
				err = workflow.ExecuteActivity(work, activityDispatch, runID, epoch, step).Get(work, out)
			}
		default:
			return nil
		}
	}

	return err
}

func waitForApproval(ctx workflow.Context, approvals workflow.ReceiveChannel, expires time.Time) {
	timerCtx, cancelTimer := workflow.WithCancel(ctx)
	defer cancelTimer()

	selector := workflow.NewSelector(ctx)
	selector.AddReceive(approvals, func(c workflow.ReceiveChannel, _ bool) { c.Receive(ctx, nil) })
	selector.AddFuture(
		workflow.NewTimer(timerCtx, expires.Sub(workflow.Now(ctx))+time.Second),
		func(workflow.Future) {},
	)
	selector.Select(ctx)
}

// stopped reports an activity refusal meaning another actor already decided the run.
func stopped(err error) bool {
	switch ErrorClass(err) {
	case ClassTerminal, ClassSuperseded, ClassNotFound, ClassStaleEpoch:
		return true
	default:
		return false
	}
}

// finish records a workflow-decided terminal outcome in a disconnected context, so it runs even
// after the workflow was cancelled.
func finish(ctx workflow.Context, runID, status, reason string) error {
	ctx, _ = workflow.NewDisconnectedContext(ctx)
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 15 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval: time.Second, BackoffCoefficient: 2, MaximumInterval: 30 * time.Second, MaximumAttempts: 20,
			NonRetryableErrorTypes: []string{ClassNotFound, ClassInvalid},
		},
	})

	err := workflow.ExecuteActivity(ctx, activityFinish, runID, status, reason).Get(ctx, nil)
	if err != nil && ErrorClass(err) == ClassNotFound {
		return nil
	}

	return err
}

// AgentActivities adapts the agent owner's durable operations to Temporal activities.
type AgentActivities struct {
	Runs     *agent.Service
	ModelFor func(request []byte) (ai.InvocationModel, error)
}

func (a *AgentActivities) register(w worker.Worker) {
	w.RegisterWorkflowWithOptions(AgentRunWorkflow, workflow.RegisterOptions{Name: agentWorkflow})
	w.RegisterActivityWithOptions(a.claim, activity.RegisterOptions{Name: activityClaim})
	w.RegisterActivityWithOptions(a.step, activity.RegisterOptions{Name: activityStep})
	w.RegisterActivityWithOptions(a.dispatch, activity.RegisterOptions{Name: activityDispatch})
	w.RegisterActivityWithOptions(a.finish, activity.RegisterOptions{Name: activityFinish})
	w.RegisterActivityWithOptions(a.code, activity.RegisterOptions{Name: activityCode})
	w.RegisterActivityWithOptions(a.release, activity.RegisterOptions{Name: activityRelease})
	w.RegisterActivityWithOptions(a.reserve, activity.RegisterOptions{Name: activityReserve})
	w.RegisterActivityWithOptions(a.settle, activity.RegisterOptions{Name: activitySettle})
}

func (a *AgentActivities) claim(
	ctx context.Context,
	runID, workflowRunID string,
) (result AgentClaim, returnedErr error) {
	defer measureActivity(ctx)(&returnedErr)

	id, err := uuid.Parse(runID)
	if err != nil {
		return AgentClaim{}, sanitize(ctx, Classify(err, ClassInvalid, false))
	}

	c, err := a.Runs.ClaimDurable(ctx, id, workflowRunID)
	if err != nil {
		return AgentClaim{}, sanitize(ctx, classifyAgent(err))
	}

	return AgentClaim{Epoch: c.Epoch, MaxSteps: c.MaxSteps, Deadline: c.Deadline}, nil
}

func (a *AgentActivities) step(
	ctx context.Context,
	runID string,
	epoch int64,
	step int16,
) (result AgentStep, returnedErr error) {
	defer measureActivity(ctx)(&returnedErr)

	id, err := uuid.Parse(runID)
	if err != nil {
		return AgentStep{}, sanitize(ctx, Classify(err, ClassInvalid, false))
	}

	out, err := heartbeating(ctx, func(ctx context.Context) (agent.DurableStep, error) {
		return a.Runs.StepDurable(ctx, id, epoch, step, a.ModelFor)
	})
	if err != nil {
		return AgentStep{}, sanitize(ctx, classifyAgent(err))
	}

	return AgentStep{Terminal: out.Terminal, Calls: out.Calls}, nil
}

func (a *AgentActivities) dispatch(
	ctx context.Context,
	runID string,
	epoch int64,
	step int16,
) (result AgentStep, returnedErr error) {
	defer measureActivity(ctx)(&returnedErr)

	id, err := uuid.Parse(runID)
	if err != nil {
		return AgentStep{}, sanitize(ctx, Classify(err, ClassInvalid, false))
	}

	out, err := heartbeating(ctx, func(ctx context.Context) (agent.DurableStep, error) {
		return a.Runs.DispatchDurable(ctx, id, epoch, step)
	})
	if err != nil {
		return AgentStep{}, sanitize(ctx, classifyAgent(err))
	}

	return AgentStep{Terminal: out.Terminal, AwaitApproval: out.AwaitApproval, AwaitCode: out.AwaitCode}, nil
}

func (a *AgentActivities) code(
	ctx context.Context,
	runID string,
	epoch int64,
	step int16,
) (result AgentStep, returnedErr error) {
	defer measureActivity(ctx)(&returnedErr)

	id, err := uuid.Parse(runID)
	if err != nil {
		return AgentStep{}, sanitize(ctx, Classify(err, ClassInvalid, false))
	}

	out, err := heartbeating(ctx, func(ctx context.Context) (agent.DurableStep, error) {
		return a.Runs.CodeDurable(ctx, id, epoch, step)
	})
	if err != nil {
		return AgentStep{}, sanitize(ctx, classifyAgent(err))
	}

	return AgentStep{Terminal: out.Terminal}, nil
}

func (a *AgentActivities) reserve(
	ctx context.Context,
	runID string,
	epoch int64,
) (result AgentStep, returnedErr error) {
	defer measureActivity(ctx)(&returnedErr)

	id, err := uuid.Parse(runID)
	if err != nil {
		return AgentStep{}, sanitize(ctx, Classify(err, ClassInvalid, false))
	}

	out, err := a.Runs.ReserveDurable(ctx, id, epoch)
	if err != nil {
		return AgentStep{}, sanitize(ctx, classifyAgent(err))
	}

	return AgentStep{Terminal: out.Terminal}, nil
}

func (a *AgentActivities) settle(ctx context.Context, runID string) (returnedErr error) {
	defer measureActivity(ctx)(&returnedErr)

	id, err := uuid.Parse(runID)
	if err != nil {
		return sanitize(ctx, Classify(err, ClassInvalid, false))
	}

	return sanitize(ctx, classifyAgent(a.Runs.SettleDurable(ctx, id)))
}

func (a *AgentActivities) release(ctx context.Context, runID string) (returnedErr error) {
	defer measureActivity(ctx)(&returnedErr)

	id, err := uuid.Parse(runID)
	if err != nil {
		return sanitize(ctx, Classify(err, ClassInvalid, false))
	}

	return sanitize(ctx, classifyAgent(a.Runs.ReleaseDurable(ctx, id)))
}

func (a *AgentActivities) finish(ctx context.Context, runID, status, reason string) (returnedErr error) {
	defer measureActivity(ctx)(&returnedErr)

	id, err := uuid.Parse(runID)
	if err != nil {
		return sanitize(ctx, Classify(err, ClassInvalid, false))
	}

	return sanitize(ctx, classifyAgent(a.Runs.FinishDurable(ctx, id, status, reason)))
}

// heartbeating runs fn while heartbeating. Workflow cancellation cancels fn's context normally;
// worker shutdown cancels it with agent.ErrExecutorLost, so the owner abandons the attempt for
// another worker instead of recording a cancelled run.
func heartbeating[T any](ctx context.Context, fn func(context.Context) (T, error)) (T, error) {
	type result struct {
		value T
		err   error
	}

	inner, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	defer cancel(nil)

	done := make(chan result, 1)

	go func() {
		v, err := fn(inner)
		done <- result{v, err}
	}()

	ticker := time.NewTicker(agentHeartbeat)
	defer ticker.Stop()

	stopping := activity.GetWorkerStopChannel(ctx)
	parentDone := ctx.Done()

	for {
		select {
		case r := <-done:
			return r.value, r.err
		case <-stopping:
			cancel(agent.ErrExecutorLost)

			stopping, parentDone = nil, nil
		case <-parentDone:
			select {
			case <-activity.GetWorkerStopChannel(ctx):
				cancel(agent.ErrExecutorLost)
			default:
				cancel(context.Canceled)
			}

			stopping, parentDone = nil, nil
		case <-ticker.C:
			activity.RecordHeartbeat(ctx)
		}
	}
}

func classifyAgent(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, agent.ErrRunTerminal):
		return Classify(err, ClassTerminal, false)
	case errors.Is(err, agent.ErrSuperseded):
		return Classify(err, ClassSuperseded, false)
	case errors.Is(err, agent.ErrRunNotFound):
		return Classify(err, ClassNotFound, false)
	case errors.Is(err, agent.ErrDurableEpoch):
		return Classify(err, ClassStaleEpoch, false)
	case errors.Is(err, agent.ErrCommitUnconfirmed), errors.Is(err, agent.ErrExecutorLost):
		return Classify(err, ClassRetryable, true)
	case errors.Is(err, agent.ErrDurableNotPrepared), errors.Is(err, agent.ErrInvalidRequest),
		errors.Is(err, agent.ErrIdentityMismatch):
		return Classify(err, ClassInvalid, false)
	default:
		return err
	}
}

func agentWorkflowID(runID uuid.UUID) string { return "agent-run/" + runID.String() }

// StartAgentRun starts the run's workflow, or returns the existing one: at most one workflow
// execution ever exists per run.
func (c *Client) StartAgentRun(ctx context.Context, runID uuid.UUID) (string, error) {
	run, err := c.c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                       agentWorkflowID(runID),
		TaskQueue:                c.queue(AgentQueue),
		WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
		WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
		WorkflowExecutionTimeout: agentWorkflowSlop + 10*time.Minute,
	}, agentWorkflow, AgentRunInput{RunID: runID.String()})
	if err != nil {
		if _, ok := errors.AsType[*serviceerror.WorkflowExecutionAlreadyStarted](err); ok {
			return "", nil
		}

		return "", err
	}

	return run.GetRunID(), nil
}

// SignalApproval wakes the run's workflow after an approval decision committed.
func (c *Client) SignalApproval(ctx context.Context, runID uuid.UUID) error {
	err := c.c.SignalWorkflow(ctx, agentWorkflowID(runID), "", ApprovalSignal, nil)
	if _, ok := errors.AsType[*serviceerror.NotFound](err); ok {
		return nil
	}

	return err
}

// CancelAgentRun asks the run's workflow to stop. A missing or closed workflow is not an error.
func (c *Client) CancelAgentRun(ctx context.Context, runID uuid.UUID) error {
	err := c.c.CancelWorkflow(ctx, agentWorkflowID(runID), "")
	if _, ok := errors.AsType[*serviceerror.NotFound](err); ok {
		return nil
	}

	return err
}

// AgentRunStatus reports the workflow status of a run; found is false if none exists.
func (c *Client) AgentRunStatus(
	ctx context.Context,
	runID uuid.UUID,
) (status enumspb.WorkflowExecutionStatus, found bool, err error) {
	desc, err := c.c.DescribeWorkflow(ctx, agentWorkflowID(runID), "")
	if err != nil {
		if _, ok := errors.AsType[*serviceerror.NotFound](err); ok {
			return 0, false, nil
		}

		return 0, false, err
	}

	return desc.RawResponse.GetWorkflowExecutionInfo().GetStatus(), true, nil
}

// ReconcileAgentRunsJob repairs cross-store gaps between agent_runs and Temporal: a durable run
// with no workflow (start lost) is started; a running run whose workflow closed without
// finalizing is finalized incomplete; nothing else is touched.
func (c *Client) ReconcileAgentRunsJob(runs *agent.Service, staleAfter time.Duration) Job {
	return Job{
		Name: "reconcile_agent_runs", Every: time.Minute, Timeout: 2 * time.Minute,
		Run: func(ctx context.Context) error {
			stale, err := runs.StaleDurableRuns(ctx, staleAfter, 100)
			if err != nil {
				return err
			}

			var errs []error

			for _, r := range stale {
				errs = append(errs, c.reconcileRun(ctx, runs, r))
			}

			return errors.Join(errs...)
		},
	}
}

func (c *Client) reconcileRun(ctx context.Context, runs *agent.Service, r agent.StaleDurableRun) error {
	status, found, err := c.AgentRunStatus(ctx, r.RunID)
	if err != nil {
		return err
	}

	switch {
	case !found && r.WorkflowRunID == "":
		_, err = c.StartAgentRun(ctx, r.RunID)
		return err
	case !found:
		return runs.FinishDurable(ctx, r.RunID, "incomplete", "workflow_lost")
	case status == enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING:
		if time.Now().After(r.Deadline.Add(agentWorkflowSlop)) {
			return c.CancelAgentRun(ctx, r.RunID)
		}

		return nil
	default:
		return runs.FinishDurable(ctx, r.RunID, "incomplete", "workflow_lost")
	}
}

// Measure activity attempts outside deterministic workflow execution.
func measureActivity(ctx context.Context) func(*error) {
	if !telemetry.Enabled() {
		return func(*error) {}
	}

	started := time.Now()
	info := activity.GetInfo(ctx)

	return func(err *error) {
		telemetry.Activity(info.StartedTime.Sub(info.ScheduledTime), time.Since(started), info.Attempt > 1, *err != nil)
	}
}
