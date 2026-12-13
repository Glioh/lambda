# ADR 0017: Temporal Durable Activity and Queue Contract (AH-ADR7)

- Status: **Accepted for implementation** — the repository owner selected Temporal as the durable
  workflow engine and job queue on 2026-12-10 ("develop the durable workflow agent infrastructure as
  well as the durable queue using Temporal"). Production activation of durable runs stays disabled
  until the AH7.5 recovery gates pass.
- Date: 2026-12-10
- Related: [AH6-D.1 #111](https://github.com/Glioh/lambda/issues/111), [AH6-D.2 #112](https://github.com/Glioh/lambda/issues/112),
  AH7 [#113](https://github.com/Glioh/lambda/issues/113)–[#117](https://github.com/Glioh/lambda/issues/117),
  ADRs [0004](0004-rewrite-backend-in-go.md), [0009](0009-agent-run-ownership-and-lifecycle.md),
  [0010](0010-agent-run-events-and-publication-races.md), [0011](0011-agent-tool-capabilities-and-threat-controls.md),
  [0013](0013-agent-billing-and-test-budget.md), [0015](0015-e2b-sandbox-boundary.md), [PRD §§5, 9–11, 16](../product/agent-harness-prd.md)
- Basis: Temporal Server 1.32.3 (`temporalio/temporal` CLI 1.10.2 dev server), Go SDK
  `go.temporal.io/sdk` v1.53.0, published at [docs.temporal.io](https://docs.temporal.io).

## Context

AH6-D required "actual published workflow and queue activity APIs" and forbade inventing them.
The roadmap assumed a Vevo workflow service that has not been published. The owner has now chosen
Temporal, a published, versioned workflow engine whose task queues also serve as Lambda's job
queue. This ADR is the AH-ADR7 workflow/queue contract. It changes three earlier assumptions:

1. **Vevo workflow → Temporal.** "Vevo owns generic workflow history" in #112 reads "Temporal owns
   workflow history and task-queue delivery". Lambda still owns policy and authoritative business
   state; no second workflow engine is written in Go.
2. **AH6-I is no longer an AH6-D/AH7 entry dependency.** Durable runs invoke models through the
   existing `ai` adapters. Published Vevo inference (#108–#110) remains a separate gate and is not
   implied by this ADR, and this ADR does not imply it.
3. **ADR 0004 amendment.** Its no-queue, request-goroutine rule remains the behavior of ordinary
   Chat completions. Durable agent runs and maintenance jobs may run on Temporal workers. The
   "future custom Rust workflow runtime" in `ARCHITECTURE.md` is superseded for agent runs.

## Decision

### Ownership

| Concern                                                                                  | Owner                                                      |
| ---------------------------------------------------------------------------------------- | ---------------------------------------------------------- |
| Run, invocation, attempt, tool-execution, nested-call and event rows; run policy/budgets | `agent` (PostgreSQL, authoritative)                        |
| Chat publication, generation fences                                                      | `chat`                                                     |
| Holds, settlement, unknown-usage liability                                               | `usage`                                                    |
| Sandbox allocations/teardown, artifacts                                                  | `sandbox`, `artifact`                                      |
| Execution history, timers, signals, cancellation delivery, activity retries, task queues | Temporal                                                   |
| Temporal client/worker lifecycle, workflow definitions, activity adapters, schedules     | new `internal/durable` (sole importer of `go.temporal.io`) |

`durable` depends on owner services; no owner imports `durable`. Workflow code only sequences
activities and reacts to signals/timers; every decision that reads or writes business state runs in
an activity that calls the owning service. Temporal history is never consulted as business truth:
a Temporal query is not a user-facing state API.

### Payload rule (privacy and deletion)

Workflow inputs, activity inputs/results, signals, memos, search attributes and failure messages
carry only identifiers, epochs, step indexes, enumerated outcome classes and digests. They never
carry prompts, model output, tool arguments/results, artifact bytes, continuation state or
credentials. Chat/Workspace deletion must remove content from PostgreSQL and R2; Temporal history
is retained per namespace retention and cannot be selectively erased, so it must never hold content.
`durable` installs a payload converter that rejects any payload over 2 KiB and a failure converter
that replaces error messages with their class. Tests assert a canary never reaches history.

### Identity, fencing and admission

| Identity             | Value                                                 | Guarantee                                                                                                   |
| -------------------- | ----------------------------------------------------- | ----------------------------------------------------------------------------------------------------------- |
| Workflow ID          | `agent-run/<run UUID>`                                | `WorkflowIDReusePolicy=RejectDuplicate`, conflict policy `UseExisting`: at most one workflow per run, ever  |
| Durable epoch        | `agent_runs.durable_epoch`, incremented by `claim`    | Every durable write is conditional on the epoch; a stale workflow execution or zombie attempt cannot commit |
| Invocation           | Stable per `(run, step)`                              | A retried step replays a recorded result; never re-invokes when a completed attempt exists                  |
| Attempt              | New UUID per activity attempt                         | Correlation and settlement only; never the logical identity                                                 |
| Tool execution       | `(run, invocation, call)` + canonical argument digest | Existing `reserved`/`completed` record; completed replays, reserved is classified below                     |
| Maintenance schedule | `maintenance/<job>`                                   | Overlap policy `Skip`; one schedule per job                                                                 |

The `claim` activity binds the run to the Temporal workflow execution: in one transaction under the
run lock it verifies the run is `running`, owned, not superseded and in `durable` mode, increments
`durable_epoch` and records the Temporal run ID. Temporal guarantees a single open execution per
workflow ID; the epoch additionally fences an execution that was reset or replaced and any activity
attempt still running after its workflow moved on.

Admission stays in Lambda: the start path keeps AH5 holds, per-run caps and operator admission.
Worker concurrency is bounded by `MaxConcurrentActivityExecutionSize` and
`MaxConcurrentWorkflowTaskExecutionSize`; queue backlog is visible through Temporal and the
operations API, not through an unbounded in-process channel.

### Activities, timeouts and retry classes

Activity names are versioned (`agent.v1.*`, `maintenance.v1.*`). A behavior change ships as a new
name or behind `workflow.GetVersion`; old workers keep the old name until their histories drain.

| Activity               | Start-to-close / heartbeat        | Retry policy                                                                             | Non-retryable classes                                           |
| ---------------------- | --------------------------------- | ---------------------------------------------------------------------------------------- | --------------------------------------------------------------- |
| `agent.v1.claim`       | 10 s / —                          | 1 s ×2, max 5 attempts                                                                   | `not_found`, `terminal`, `superseded`, `stale_epoch`, `invalid` |
| `agent.v1.step`        | 120 s / 8 s (heartbeat every 2 s) | 2 s ×2, max 3 attempts; the owner caps model invocations per step at 2                   | above + `budget`, `unknown_usage_unaffordable`, `refusal`       |
| `agent.v1.dispatch`    | 120 s / 8 s (heartbeat every 2 s) | 2 s ×2, max 3 attempts; only `safe_read` and approved `idempotent` calls are re-executed | above + `effect_unknown`, `denied`, `invalid_output`            |
| `agent.v1.finalize`    | 15 s / —                          | 1 s ×2 capped 30 s, max 20 attempts                                                      | `not_found` (Chat deleted: nothing to publish)                  |
| `agent.v1.release`     | 60 s / —                          | 5 s ×2 capped 5 min, max 10 attempts                                                     | none; exhaustion leaves `cleanup_pending` for the sandbox sweep |
| `maintenance.v1.<job>` | 5 min / 30 s                      | 30 s ×2, max 3 attempts                                                                  | none                                                            |

Model invocation is read-only but paid. A retry of `step` is allowed only when the earlier attempt
is recorded (`failed`/`cancelled`/`unknown`) and AH5 accounting can settle the earlier attempt's
usage (unknown usage settles at the reserved maximum) and admit the new one. A tool reservation
without a completed result from an earlier attempt is re-executable only for the `read` effect class
under a new execution attempt; any other effect class is `effect_unknown` and requires AH7.2
reconciliation or AH7.3 approval before another attempt. External writes stay disabled until AH7.3.

### Signals, timers and cancellation

- **Cancel:** the HTTP cancel path records intent in PostgreSQL first, then calls
  `RequestCancelWorkflow`. The workflow observes cancellation, stops scheduling new work, and runs
  `finalize(cancelled)` and `release` in a disconnected context. Cancellation delivered before intent
  commits is impossible because the API orders them; intent without delivery is repaired by the
  reconciler.
- **Approval (AH7.3):** signal `approval.v1` carries only an approval ID. The workflow waits on
  the signal or an expiry timer; the next activity re-reads and consumes the approval record under
  the run lock, rejecting changed digests, expired, revoked or already consumed approvals.
- **Deadline:** a workflow timer bounds total run time; expiry finalizes `failed/deadline`.

### Reconciliation of cross-store gaps

| Gap                                                                   | Resolution                                                                                                       |
| --------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------- |
| Activity committed in PostgreSQL, completion ack to Temporal lost     | Temporal retries; the activity finds the committed record and returns it without external I/O                    |
| Provider/connector responded, record commit lost                      | Retry finds the attempt `started` without a result → records `unknown`; settlement and effect class decide retry |
| Run committed in `durable` mode, `StartWorkflow` failed or unknown    | Start is idempotent by workflow ID; `maintenance.v1.reconcile_runs` restarts durable runs with no workflow       |
| Workflow failed/terminated without a terminal run                     | Reconciler finalizes `incomplete/workflow_lost` and releases resources                                           |
| Run terminal in PostgreSQL (cancel, supersede, delete), workflow open | Activities fail `terminal`/`not_found`; the workflow exits; the reconciler cancels stragglers                    |
| Worker crash or lease loss                                            | Heartbeat timeout reschedules on another worker; epoch and record checks make the retry replay or classify       |
| Paid retry with unknown usage                                         | Settle at reserved maximum before admitting a retry; never double-settle (settlement keyed by attempt)           |

### Queue: workflow-mediated vs direct jobs

Temporal task queue `lambda-agent` carries agent workflows and their activities. Task queue
`lambda-maintenance` carries scheduled maintenance: object deletion retries (ADR 0004
amendment), attachment and artifact expiry and daily orphan sweeps, sandbox cleanup sweep, AH5
billing reconciliation and durable-run reconciliation. Each job runs through
exactly one path: when `TEMPORAL_ADDRESS` is configured, `cmd/api` does not start the in-process
sweepers and the worker registers Temporal Schedules instead; without Temporal, the in-process
loops remain. Run-scoped cleanup (`release`) is scheduled only by the run workflow, never also by a
schedule; the sandbox sweep remains the backstop for its exhausted retries, which is the existing
lease-protected path, not a second scheduler of the same activity.

### Observation (AH7.4)

Run progress is an append-only `agent_run_events` table with a per-run monotonic sequence written
in the same transaction as the state change it describes. SSE resumes from `Last-Event-ID`; an
expired cursor returns a snapshot event, then continues. Observers never block workers. A browser
disconnect does not cancel a durable run.

### Deployment

`cmd/worker` hosts the Temporal worker; `cmd/api` may host one in development. Graceful shutdown
stops polling, lets in-flight activities finish within `WorkerStopTimeout` (25 s), then cancels
them; their heartbeats lapse and Temporal retries elsewhere. `apps/api/compose.yaml` provides a
Temporal dev server for tests. Production namespace, retention (proposed 7 days, consistent with
the payload rule) and Temporal Cloud vs self-hosting are deployment decisions outside this ADR.

## Consequences

- AH6-D can be implemented and tested against a real engine; AH7 builds on it without waiting for
  Vevo. AH6-I stays open on its own gate.
- Temporal becomes a required dependency only when durable mode or Temporal-backed maintenance is
  configured; ordinary Chat and request-owned agent runs are unchanged.
- Workflow determinism constraints apply to `durable` workflow code; the Temporal replayer is run
  in tests against recorded histories to catch nondeterministic changes.
- Rejected: Temporal as source of truth for run state (breaks deletion and existing transactions);
  an in-Go workflow engine (#112 forbids it); a separate message broker for maintenance (Temporal
  task queues and schedules already provide retryable, leased delivery).

## Amendment 2026-12-12: real effects inside durable steps (#113)

Durable steps originally ran only the scripted mock model, refused opaque continuation and never
offloaded context. This amendment records how real effects keep the payload rule and converge
after retries. Everything below stays behind `AGENT_DURABLE_ENABLED`.

### Model, connector, continuation and context

- **Live model.** `agent.DurableModelFor(live)` runs a request that names a scripted scenario on
  the deterministic mock and any other request on the configured `ai` adapter; with none
  configured it fails closed (`failed/invalid_config`). The GitHub MCP configuration may run
  durably when its connector is wired; dispatch keeps the shared trusted boundary, with a
  per-activity connector time budget (each call keeps its own timeout and the run keeps its
  four-execution cap).
- **Continuation.** An accepted continuation is written to `agent_durable_continuations` in the
  transaction that records its attempt; the attempt's committed result already carries its
  digest. The next step reloads it from the previous step's authoritative attempt, re-checks the
  digest and resumes only on the identical adapter route. A missing or altered row ends the run
  `incomplete/continuation_lost`; another route ends it `incomplete/unsupported_continuation`.
  Continuation is content: it never enters workflow history and cascades with the Chat.
- **Context offload (AH5.1).** Steps prepare context exactly like request-owned runs, but each
  offloaded tool result is published with `artifact.PublishJSONOnce` under the identity
  `uuidv5(run, "agent-durable-context:" + call)`. A retried step recomputes the same decisions
  and gets the committed Artifact back; a pending row from an interrupted attempt is completed
  under its identity-derived key; a spent (incomplete) identity is never reused. Context is
  prepared before the attempt row is started, so a failed or retried publication never consumes
  one of the step's two paid attempts. Artifact publication therefore runs inside the versioned
  `agent.v1.step` activity, fenced by the epoch check and idempotent by identity, rather than as
  a separate activity: it has no effect beyond its committed row.

### Code Mode and sandbox lifecycle

- **Activities.** `agent.v1.code` (120 s / 8 s heartbeat, retry as `agent.v1.dispatch`) runs one
  Code Mode call; `agent.v1.release` (60 s, 5 s ×2 capped 5 min, 10 attempts) destroys the
  sandbox of a terminal run and is a no-op for a running one, so a stale execution can never tear
  down the current one's sandbox. Dispatch stops before a Code Mode call (`AwaitCode`); the
  workflow runs `agent.v1.code`, then dispatch continues after it. Release runs in a disconnected
  context when the workflow closes, after cancellation too; exhaustion leaves the allocation
  `cleanup_pending` for the sandbox sweep. Both are behind `workflow.GetVersion("agent-effects")`
  version 1, and a history captured from the pre-amendment workflow is replayed in tests.
- **Recorded inputs.** Before any sandbox work `agent_durable_code_executions` records, under the
  durable row lock and epoch, the code digest, the digest of runtime + determinism prelude +
  bridge bootstrap, the runtime, a 32-bit PRNG seed and a frozen clock. The prelude pins
  `Math.random`, `Date`/`Date.now`, `performance.now`, `process.hrtime`, `crypto.randomBytes`,
  `crypto.randomUUID` and `getRandomValues` to them. Nested tool calls already have stable,
  digest-checked identities and replay committed results. This is a replay constraint for
  cooperative guest code, not an isolation control; request-owned Code Mode is unchanged.
- **Crash outcomes.** A committed result replays without execution. A record left `started` is
  classified by the next attempt after it destroys any leftover sandbox: if the run never had a
  sandbox allocation no guest ran, so the call is retried once under the recorded seed and clock
  (and only if the recorded guest program digest still matches); otherwise the run's one sandbox
  (ADR 0015) is spent and the guest may have run, so the run ends
  `incomplete/code_effect_unknown`. The guest never runs twice and no sandbox outlives the
  activity attempt that classifies it.
- **Wiring.** `cmd/worker` enables durable Code Mode only when E2B is configured and both
  `AGENT_CODE_DISABLED` and `AGENT_SANDBOX_DISABLED` are false; both default to disabled.

### Billing inside durable steps (AH5, ADR 0013)

- **Quote.** With a rate card configured (`AGENT_DURABLE_MODEL`, `AGENT_DURABLE_RATE_VERSION`,
  `AGENT_DURABLE_RATES`; a live model without one fails config), detach freezes a quote on
  `agent_durable_runs.quote`: rate card, ceiling = (model invocation budget + 1 paid retry) ×
  the uncached worst case of one invocation, plus one 30 s sandbox budget when Code Mode is
  wired; a five-minute expiry and dispatch window; a fingerprint over run, rate version,
  ceilings and request. A ceiling over $1 refuses the detach. Detach is the owner's confirmation
  on the engineering route; the user-facing quote screen is still product work.
- **Reserve.** `agent.v1.reserve` (short retry policy, version 2) converts the quote into the
  run's hold with `usage.ReserveAgent`, idempotent by run and fingerprint. An unaffordable hold or
  a quote that expired before its first reservation ends the run `budget_exhausted/billing`
  before any paid work. A billed deployment refuses a paid model for an unquoted run
  (`failed/billing_unavailable`).
- **Admission.** Every paid operation is admitted before I/O under a stable identity: each model
  attempt by its attempt ID (admitted before the attempt row starts, so a crash in between only
  over-reserves), each Code Mode execution by `uuidv5(run, invocation, call, attempt)`. A
  refused admission ends the run `budget_exhausted/billing`; replays admit nothing.
- **Settle.** `agent.v1.settle` runs when the workflow closes (after release, disconnected, 20
  attempts) and computes facts only from committed rows that cannot change once the run is
  terminal: summed attempt usage, durable attempts without a recorded result, Code Mode calls.
  All-final usage settles one charge; any unknown component (an unrecorded attempt, unmetered
  sandbox time under a non-zero sandbox rate) keeps the bill pending for
  `agent_billing_reconcile`; platform faults (`durable_activity_failed`, `durable_claim_failed`,
  `workflow_lost`, `continuation_lost`, `billing_identity`) are waived. Retries compute identical
  facts, and `usage.SettleAgent` accepts only the identical settlement digest, so a retry, a
  second closing workflow or the reconciler never settles twice.
- **Approval waits: bounded dispatch-window extension (decision).** An approval may wait up to
  five minutes, so the post-approval model step can fall outside the quote's five-minute
  dispatch window. A re-quote would need a fresh user confirmation in the middle of a run and
  could change prices, which AH5.2 forbids after confirmation. Instead, when dispatch consumes a
  resolved approval (approved, denied or expired), `usage.ExtendAgentDispatch` moves the hold's
  last-dispatch deadline to now + 5 min, keyed by the approval ID (idempotent), at most four
  times and never past 30 minutes after the hold. Ceiling, rate card and exposure limits do not
  change, so an extension adds no liability; `reconcile_by` moves with it (72 h after the last
  dispatch). A refused extension is not hidden: the next paid step is refused admission and the
  run ends `budget_exhausted/billing`. A run that idles past its window without an approval is
  refused the same way.

### Persistent Temporal

Production durable mode needs PostgreSQL-backed (or Temporal Cloud) persistence and a dedicated
namespace with 7-day retention; the dev server is test-only. `apps/api/compose.yaml` adds a
`temporal-persistent` profile (PostgreSQL 17, `temporalio/server:1.32.2`, schema via
`temporalio/admin-tools:1.32.3`, namespace `lambda` with 168 h retention on port 57234) next to the
unchanged in-memory `temporal` service on 57233. Requirements and operations are in
`apps/api/ARCHITECTURE.md` and the AH7 runbook.
