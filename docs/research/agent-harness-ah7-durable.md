# AH6-D / AH7 durable runs on Temporal: evidence, recovery matrix and runbook

- Date: 2026-12-10
- Branch: `feat/ah-durable-temporal` (based on `docs/agent-harness-roadmap` `1e958a8`)
- Decision: [ADR 0017](../adr/0017-temporal-durable-activity-contract.md); placement in
  [`apps/api/ARCHITECTURE.md`](../../apps/api/ARCHITECTURE.md) ("Durable runs and the job queue")
- Engine under test: Temporal Server 1.32.3 dev server (`temporalio/temporal:1.10.2`, in-memory
  persistence), Go SDK `go.temporal.io/sdk` v1.53.0, PostgreSQL 17. Windows 11 host, Docker Desktop.
- Spend: $0. Scripted mock models, the OpenAI adapter against `internal/ai/mockllm` (real wire
  protocol, no provider), the GitHub MCP stdio fixture, the in-memory sandbox fake running the
  real Code Mode bootstrap in a local `node`, and a mock ticket backend. No E2B VM, no paid model.
- Updated 2026-12-12 (#113 remaining scope): live model and connector, Code Mode and sandbox
  activities, AH5 billing, persistent Temporal. Decisions: ADR 0017 amendment 2026-12-12.

## What exists

| Issue                 | Delivered                                                                                                                                                                                                                                                                                    |
| --------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| #111 AH6-D.1          | ADR 0017: ownership, identifier-only payloads, workflow ID + epoch fencing, versioned activities and retry classes, signals/timers, reconciliation table, one scheduler per maintenance job                                                                                                  |
| #112 AH6-D.2          | `internal/durable`: client/worker lifecycle, 2 KiB payload codec, class-only failures, `agent.run.v1` workflow, maintenance Schedules, depguard rule; `cmd/worker`; compose `temporal` service                                                                                               |
| #113 AH7.1            | `agent/durable.go`: prepare/claim/step/dispatch/finish activities rebuilt from committed rows; deterministic invocation identity; unknown attempts; executor-lost cause; reconciler job; in-process sweeps replaced by Schedules when Temporal is set                                        |
| #114 AH7.2            | Result-less reservations: `safe_read` re-executed once (single-use reclaim token), `idempotent` writes re-sent under the original execution key, every other class `incomplete/tool_effect_unknown`                                                                                          |
| #115 AH7.3            | `agent_approvals`: exact tool version + canonical digest, owner decision with echoed digest, single consumption under the run fence, signal or expiry wake-up without holding a worker, explicit denied/expired results; approval HTTP API                                                   |
| #116 AH7.4            | `POST …/detach`, `GET …/observe` (committed-fact projection with monotonic ids, `Last-Event-ID` resume); disconnect does not cancel; cancel commits then cancels the workflow                                                                                                                |
| #117 AH7.5 (this doc) | Recovery tests on real Temporal + PostgreSQL, a randomized transition-model property, runbook below                                                                                                                                                                                          |
| #113 remaining scope  | Live `ai` adapter and GitHub connector in durable steps; continuation in PostgreSQL; idempotent context offload; `agent.v1.code`/`agent.v1.release` with recorded Code Mode inputs; `agent.v1.reserve`/`agent.v1.settle` with a bounded approval-wait extension; persistent Temporal profile |

## Recovery matrix

"Real" means the real Temporal dev server and real PostgreSQL; "PG" means PostgreSQL with the
activity functions called directly (the same code the workers run).

| Fault                                                     | Expected outcome                                                                                             | Test                                                                                                  | Infra      |
| --------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------- | ---------- |
| Worker stops while the model call is in flight            | Attempt left `started` → `unknown`; one retry on another worker; one publication                             | `TestWorkerLossFailsOverWithoutDuplicatePublication`                                                  | Real       |
| Worker stops around the step's acknowledgement            | Retry replays the committed result: one model call, one publication                                          | `TestAcknowledgementLossReplaysCommittedStep`                                                         | Real       |
| Provider answered, record never committed (twice)         | Second retry refused; `incomplete/invocation_unknown`; no third call                                         | `TestDurableUnknownAttemptIsBoundedNotSuccess`                                                        | PG         |
| Duplicate start / start after completion                  | Same workflow; no second execution or attempt                                                                | `TestAgentRunWorkflowEndToEndKeepsContentOutOfHistory`                                                | Real       |
| `StartWorkflow` lost after the durable record committed   | Reconciler starts it                                                                                         | `TestReconcilerStartsLostWorkflowStart`                                                               | Real       |
| Workflow vanished while the run is `running`              | Reconciler finalizes `incomplete/workflow_lost`                                                              | `TestReconcilerFinalizesRunWhoseWorkflowVanished`                                                     | Real       |
| Stale workflow execution / epoch                          | `stale_epoch`, no model call                                                                                 | `TestDurableClaimFencesStaleEpochAndRequestOwner`                                                     | PG         |
| Request-owned and durable execution of one run            | Mutually exclusive                                                                                           | same                                                                                                  | PG         |
| Tool reservation committed, result lost (safe read)       | Reclaimed once, re-executed; a second loss is unknown                                                        | `TestDurableDispatchReservedWithoutResultIsUnknownEffect`                                             | PG         |
| Approved write sent, result lost                          | Re-sent under the same key; backend deduplicates; one effect                                                 | `TestApprovedWriteLostResultIsResentUnderSameKey`                                                     | PG         |
| Approval wait, decision by signal                         | Workflow resumes, one write                                                                                  | `TestApprovalSignalResumesWaitingWorkflow`                                                            | Real       |
| Approval denied / expired                                 | Explicit tool result, no backend call                                                                        | `TestApprovalDenialAndExpiryAreExplicitResults`                                                       | PG         |
| Changed digest / foreign user / second decision           | Rejected                                                                                                     | `TestApprovalGatesWriteAndConsumesOnce`                                                               | PG         |
| Write without the durable approval path                   | Fails closed before the backend                                                                              | `TestWriteToolUnavailableWithoutApprovalPath`                                                         | PG         |
| User cancel during a model call                           | `cancelled`, at most one publication                                                                         | `TestCancelStopsDurableRun`                                                                           | Real       |
| Workspace deleted during a run                            | Nothing published; rows cascade; workflow completes cleanly                                                  | `TestWorkspaceDeletionDuringDurableRunPublishesNothing`                                               | Real       |
| Chat history change during a run                          | `superseded`; no stale publication                                                                           | `TestHistoryChangeSupersedesDurableRun`                                                               | Real       |
| Content in a workflow input/result                        | Codec rejects payloads over 2 KiB; canary never in history                                                   | `TestPayloadLimitRejectsContent`, end-to-end canary                                                   | Real       |
| Browser closes and reopens                                | Observe resumes from `Last-Event-ID`; cursor past end returns nothing                                        | `TestDetachedRunIsObservableAfterReconnect`                                                           | PG         |
| PostgreSQL unreachable while a step's result is recorded  | Activity retries after recovery; run never recorded `failed`; one publication                                | `TestPostgresOutageDuringStepRetriesInsteadOfFailing` (TCP fault proxy)                               | Real       |
| One transient database error while recording a step       | Retried, not finalized `failed/invalid_invocation` (fails without the fix)                                   | `TestDurableTransientRecordFailureRetries`                                                            | PG         |
| Temporal frontend unreachable while a step completes      | Result commits in PostgreSQL; after recovery the workflow closes; one model call                             | `TestTemporalOutageDuringStepConverges` (TCP fault proxy)                                             | Real       |
| Live OpenAI-wire model + GitHub connector in steps        | Tool call, connector dispatch, final answer; step and dispatch replays make no second request or execution   | `TestDurableLiveModelDrivesGitHubConnector`                                                           | PG         |
| Live model on a worker; content and continuation canaries | Run succeeds; task, answer and continuation bytes never in history                                           | `TestLiveModelDurableRunKeepsContentAndContinuationOutOfHistory`                                      | Real       |
| Next step runs on another worker (continuation)           | Continuation reloaded from PostgreSQL, digest-checked; cascades with the Chat                                | `TestDurableContinuationResumesFromPostgres`                                                          | PG         |
| Continuation row lost / different adapter route           | `incomplete/continuation_lost` / `incomplete/unsupported_continuation`, no call                              | same                                                                                                  | PG         |
| Step fails after context offload, before its attempt      | Retry republishes nothing; same Artifact reference; no paid attempt spent                                    | `TestDurableContextOffloadPublishesOnceAcrossRetries`                                                 | PG         |
| Offload publication interrupted (pending row)             | Retry completes the same identity; a spent identity is never reused                                          | `TestPublishJSONOnceCompletesAnInterruptedPublication`                                                | PG         |
| Code Mode result committed, acknowledgement lost          | Replay; guest runs once; PRNG/clock pinned to recorded seed and clock                                        | `TestDurableCodeModeRecordsInputsAndReplays`                                                          | PG         |
| Code Mode on a worker                                     | Own activity; guest once; sandbox released; guest content out of history; replays                            | `TestCodeModeRunsAsItsOwnDurableActivity`                                                             | Real       |
| Worker lost mid-guest (and teardown failing)              | Next attempt destroys the leftover sandbox; `incomplete/code_effect_unknown`; guest once; no live sandbox    | `TestDurableCodeWorkerLossIsUnknownAndLeaksNoSandbox`, `TestCodeModeWorkerLossEndsUnknownWithoutLeak` | PG, Real   |
| Worker lost after recording the call, before a sandbox    | One retry under the same seed and clock; result pinned                                                       | `TestDurableCodeRetriesWhenNoSandboxWasAllocated`                                                     | PG         |
| Stale epoch Code Mode attempt                             | `stale_epoch`, no execution                                                                                  | `TestDurableCodeModeRecordsInputsAndReplays`                                                          | PG         |
| Pre-amendment workflow history                            | Replays on the new workflow code (`agent-effects` version gate)                                              | `TestPreEffectsHistoryStillReplays` (+ replay of new histories)                                       | Replayer   |
| Billed run: replays, repeated settlement                  | One hold, one admission per attempt, one charge equal to the metered price                                   | `TestDurableBillingReservesAdmitsAndSettlesOnce`, `TestBilledDurableRunSettlesOnce`                   | PG, Real   |
| Unaffordable hold / unquoted paid run                     | `budget_exhausted/billing` / `failed/billing_unavailable` before any model call                              | `TestDurableBillingRefusesAnUnaffordableRun`, `TestDurableBillingRefusesUnquotedPaidRuns`             | PG         |
| Unknown usage / platform fault                            | Bill stays pending / waived at $0                                                                            | `TestDurableBillingUnknownUsageStaysPendingAndFaultsAreWaived`                                        | PG         |
| Worker lost during a billed model call                    | Retry admitted within the hold; lost usage unknown, bill pending, never settled twice                        | `TestBilledWorkerLossKeepsUnknownUsagePending`                                                        | Real       |
| Approval wait outlasts the 5-minute quote window          | Decision extends the window once (keyed by approval); ceiling unchanged; without it the next step is refused | `TestDurableApprovalWaitExtendsTheDispatchWindow`, `TestExtendAgentDispatchIsBoundedAndIdempotent`    | PG         |
| Temporal server restart while a workflow waits            | History survives (PostgreSQL); signal resumes; one write                                                     | `TestPersistentTemporalSurvivesServerRestart` (profile `temporal-persistent`)                         | Persistent |
| Random interleavings of the above                         | ≤1 publication, absorbing terminal, ≤2 calls per invocation, classified errors                               | `TestDurableTransitionModel` (rapid stateful, 150 cases passed)                                       | PG         |

Outage testing found one real defect: inside a durable step, a transient database error while
recording the model result (or during tool dispatch) fell through to the request-owned failure
path and could finalize the run `failed/invalid_invocation` or `failed/tool_error` if the database
answered again in time. Durable contexts now return such errors for an activity retry; definite
refusals keep their terminal outcomes and request-owned behavior is unchanged.

The transition-model property found one modelling error during development: injecting a "lost"
tool result after the workflow had already moved to the next step makes history reconstruction
fail with `ErrIdentityMismatch`. Committed results never disappear in reality, so the injection is
now limited to the window in which the dispatch is unacknowledged. The same review made the
per-step attempt bound atomic (counted under the durable row lock), so a zombie attempt delivered
concurrently with its retry still invokes the model at most twice.

## Not proven here

- **Long outages.** Outages are injected with in-process TCP fault proxies (seconds long), and the
  persistent-server restart is one short restart. An outage longer than the activity retry budget
  ends the run `incomplete/durable_activity_failed` once the database returns.
- **Production Temporal.** The `temporal-persistent` compose profile proves restart survival
  locally; TLS, namespace credentials, backups and Temporal Cloud vs self-hosting are deployment
  work. Durable mode stays behind `AGENT_DURABLE_ENABLED`.
- **Paid providers and real VMs.** The live path is the real OpenAI adapter against the mock
  server; no paid model was called. Code Mode ran the real bootstrap in a local `node` behind the
  sandbox fake, not in an E2B VM (`live_code_test.go` remains the VM check, skipped without a
  key). The GitHub connector ran over the stdio fixture, not the pinned binary. No adapter in the
  repository emits continuation yet; the continuation path is proven with a route-bound wrapper.
- **Code Mode re-execution after a sandbox existed.** By design it never happens (one sandbox per
  run, ADR 0015): such a crash ends `incomplete/code_effect_unknown`. The determinism prelude
  constrains cooperative guest code only; it is not an isolation control.
- **Billing.** Sandbox time has no metering source, so a billed run that used Code Mode under a
  non-zero sandbox rate stays pending and is waived at its deadline. Tax, payment integration
  and the user-facing quote screen remain product work; detach is the confirmation on the
  engineering route. A run idle past its dispatch window without an approval is refused, not
  extended.
- **Connector time budget** is per activity (each call keeps its timeout; the run keeps its
  four-execution cap), not one 30 s budget across the whole durable run.
- **Multi-process clock skew and Temporal visibility at scale**; capacity numbers are in AH8.1.

## Runbook

Operate with `cmd/worker` running next to `cmd/api`; `TEMPORAL_ADDRESS` set on both.
`AGENT_DURABLE_ENABLED=true` only for engineering users until these gates are reviewed.

| Symptom                                                           | Check                                                                                                                                   | Action                                                                                                                                                                                                                     |
| ----------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Temporal unreachable                                              | `temporal operator cluster health`; API logs `durable start deferred to reconciliation`                                                 | Detach keeps committing; runs wait. Restore Temporal; the `reconcile_agent_runs` schedule starts missing workflows. Kill switch: unset `AGENT_DURABLE_ENABLED` (detach returns 404; request-owned runs unaffected).        |
| Worker down / backlog                                             | Temporal UI task-queue pollers for `<prefix>-agent` and `<prefix>-maintenance`                                                          | Start more `cmd/worker` processes; concurrency is bounded per process (16 activities, 8 workflow tasks).                                                                                                                   |
| Runs stuck `running`                                              | `SELECT run_id, epoch, workflow_run_id, deadline FROM agent_durable_runs d JOIN agent_runs r ON r.id=d.run_id WHERE r.status='running'` | Past `deadline` + 5 min, the reconciler cancels the workflow; a closed workflow is finalized `incomplete/workflow_lost`. To force: `POST /api/agent-runs/{id}/cancel` as the owner.                                        |
| `incomplete/invocation_unknown`                                   | `agent_durable_attempts` rows with `state='unknown'`                                                                                    | A model call may have been billed without a recorded result. Treat usage as unknown at the reserved maximum (ADR 0013). Do not retry automatically; the user may start a new run.                                          |
| `incomplete/tool_effect_unknown`                                  | `agent_tool_executions` `reserved` without result; `agent_durable_tool_reclaims`                                                        | Reconcile with the target system by execution ID before any manual retry. Never re-run a `no_retry` tool blindly.                                                                                                          |
| Approval stuck                                                    | `SELECT * FROM agent_approvals WHERE state='pending'`                                                                                   | It expires at `expires_at` and becomes an explicit `expired` result. A decision whose signal was lost is picked up when the expiry timer fires.                                                                            |
| Event lag in the UI                                               | `GET /api/agent-runs/{id}/observe` polls committed rows every 500 ms                                                                    | Lag beyond a second means the database is slow, not Temporal. Observers never block workers.                                                                                                                               |
| Orphan resources                                                  | Schedules `maintenance/*` in Temporal; `sandbox_allocations` `cleanup_pending`                                                          | Schedules run attachment/artifact/sandbox sweeps and billing reconciliation (overlap Skip). If Temporal is removed, unset `TEMPORAL_ADDRESS` and `cmd/api` restarts the in-process loops; delete the schedules explicitly. |
| Payload error `durable payload exceeds the identifier-only limit` | Worker logs                                                                                                                             | A code change tried to put content in history. Treat as a privacy bug; fix the activity signature.                                                                                                                         |
| `incomplete/code_effect_unknown`                                  | `agent_durable_code_executions` (`state`, `sandbox_allocation_id`); `sandbox_allocations`                                               | The guest may have run once. Its sandbox is destroyed (or `cleanup_pending` for the sweep). Do not re-run the call; the user may start a new run.                                                                          |
| `incomplete/continuation_lost`                                    | `agent_durable_continuations` for the previous step's attempt                                                                           | Provider state was lost or altered; never resume without it. The run is waived as a platform fault.                                                                                                                        |
| Billing pending                                                   | `SELECT run_id, certainty, reconcile_by FROM agent_bills WHERE charge IS NULL`; `agent_bill_extensions`                                 | Unknown usage is never guessed. `agent_billing_reconcile` waives unresolved holds at `reconcile_by` (72 h after the last dispatch, moved by approval extensions).                                                          |
| `budget_exhausted/billing`                                        | `agent_bills` ceiling vs `agent_cost_operations`; quote expiry on `agent_durable_runs.quote`                                            | The hold could not cover the next paid operation, or the quote expired before reservation. No paid work ran after the refusal.                                                                                             |
| Durable Temporal setup                                            | `docker compose --profile temporal-persistent up -d` (local); `temporal operator namespace describe --namespace lambda`                 | Production: persistent store, 7-day namespace retention, schema upgrade with every server upgrade, backups, TLS. Never point durable mode at the dev server.                                                               |

## Commands

```sh
cd apps/api
docker compose -f compose.yaml up -d --wait          # PostgreSQL + Temporal
export TEST_DATABASE_URL=postgres://lambda:lambda@localhost:55433/lambda?sslmode=disable
export TEST_TEMPORAL_ADDRESS=localhost:57233 TEST_TEMPORAL_NAMESPACE=lambda-test
go test -count=1 ./internal/durable/ ./internal/agent/ ./internal/httpapi/ ./internal/config/
go test -count=1 -run TestDurableTransitionModel ./internal/agent/ -rapid.checks=150

# Restart survival on the PostgreSQL-backed profile (isolated project; never the shared stack)
docker compose -p lambda-temporal-verify -f compose.yaml --profile temporal-persistent up -d temporal-namespace
TEST_TEMPORAL_ADDRESS=localhost:57234 TEST_TEMPORAL_NAMESPACE=lambda \
TEST_TEMPORAL_RESTART="docker compose -p lambda-temporal-verify -f $PWD/compose.yaml --profile temporal-persistent restart temporal-persistent" \
  go test -count=1 -run TestPersistentTemporalSurvivesServerRestart ./internal/durable/
docker compose -p lambda-temporal-verify -f compose.yaml --profile temporal-persistent down -v
```

All Go packages passed with these variables on 2026-12-10 (`go test -count=1 ./...`), plus
`npm run format:check`, `npm run lint`, `npm run typecheck`, `npm run check:api-generated` and
`npm run check:db --workspace @lambda/api` from the repository root.
