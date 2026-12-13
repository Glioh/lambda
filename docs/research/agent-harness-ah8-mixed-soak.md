# AH8: local mixed Chat/agent soak

Date: 2026-12-10. Issues: [#118](https://github.com/Glioh/lambda/issues/118)
and [#120](https://github.com/Glioh/lambda/issues/120). Branch:
`bench/ah8-mixed-soak`, production source
`30d6a696eab060baa8d8003c63460ceb46957496` from `origin/feat/ah-durable-temporal`.
Only tests, load scripts and research evidence change. No production change or PR.

This is the owner's requested synthetic engineering experiment. It extends the
[durable baseline](agent-harness-ah8-durable-baseline.md) and
[AH7 recovery evidence](agent-harness-ah7-durable.md), using the production owner
services, real PostgreSQL and real Temporal. It does **not** establish production
capacity, an accepted release SLO, AH8.2 optimization benefit, paid activation,
or closure of the broader AH8 issue gates.

## Machine and isolation

Windows 11 Home 10.0.26200, Intel i7-13700F (16 cores, 24 logical CPUs),
31.72 GiB visible host RAM; Go 1.27.4 windows/amd64, Node 24.13.0.
Docker Desktop 29.1.3, Linux VM with 24 CPUs and 15.47 GiB RAM.
PostgreSQL `postgres:17`, Temporal `temporalio/temporal:1.10.2` dev server,
Go SDK 1.53.0/API protos 1.64.4. See [machine capture](raw/ah8-mixed-soak/machine.json)
for source, benchmark SHA-256 hashes, versions and concurrent containers.

The host, PostgreSQL and Temporal are shared with other worktrees and unrelated
containers. Host activity is uncontrolled. This agent starts no heavy check during
the timed mixed phase. The test creates, migrates and drops its own database and
uses a unique Temporal task queue. It never restarts or stops shared containers.
Temporal is in-memory: completed histories remain in the shared dev server until
its owner restarts it; this experiment does not test Temporal persistence or HA.

External spend is $0. Ordinary Chat uses the repository's deterministic
OpenAI-compatible mock server; agents use scripted models; writes go to a local
idempotent mock backend. No paid service, real model, connector, E2B, cloud storage
or external write system is contacted. Local CPU/RAM/storage are measured but not
priced; $0 external spend is not a production per-success cost estimate.

## Reproduction

From the repository root in PowerShell:

```powershell
git fetch origin
git checkout -B bench/ah8-mixed-soak origin/feat/ah-durable-temporal
# If that branch belongs to another worktree, use bench/ah8-mixed-soak-2.
# To reproduce this harness, check out its published commit instead.
docker compose -f apps/api/compose.yaml up -d --wait
npm ci
npm run format
npm run format:check
npm run lint
npm run typecheck
npm run test --workspace @lambda/loadtest
pwsh -NoProfile -File loadtest/run-mixed-soak.ps1
```

The runner requires a fresh output directory. After the recorded run, use e.g.
`-OutDir "$env:TEMP/ah8-mixed-repeat"`; do not combine evidence from separate runs.
Defaults are `-Duration 30m -ControlDuration 2m -RestartInterval 2m`.
It compiles the Go test binary into a unique temporary path, launches it hidden,
samples OS process/container resources, and removes that binary after it exits.
The environment is set explicitly; no `.env` or paid credentials are loaded:

```powershell
$env:TEST_DATABASE_URL = 'postgres://lambda:lambda@localhost:55433/lambda?sslmode=disable'
$env:TEST_TEMPORAL_ADDRESS = 'localhost:57233'
$env:TEST_TEMPORAL_NAMESPACE = 'lambda-test'
$env:MIXED_SOAK = '1'
$env:MIXED_SOAK_DURATION = '30m'
$env:MIXED_CONTROL_DURATION = '2m'
$env:MIXED_RESTART_INTERVAL = '2m'
$env:DURABLE_BENCH_OUT = Join-Path (Get-Location) 'docs/research/raw/ah8-mixed-soak'
# The runner's equivalent Go invocation, from apps/api (without its OS sampler):
go test ./internal/durable -run '^TestMixedSoak$' -count=1 -v -timeout 45m
```

Derived evidence and its independent assertion checks:

```powershell
node --import tsx loadtest/src/analyze-mixed-soak.ts docs/research/raw/ah8-mixed-soak
npm run test --workspace @lambda/loadtest
```

The Go test skips without `MIXED_SOAK=1`. Short smoke overrides exercise the
protocol but cannot pass the analyzer's 30-minute/resource-sample gates.

## Workload and measurement definitions

Fifty fixed, distinct Lambda Users own independent Project Workspaces, Chats and
runs. Thirty User lanes execute ordinary Chat completions, ten request-owned
agent runs and ten durable runs. Each lane admits one operation on a five-second
schedule, offset by 100 ms per lane. A lane executes sequentially, so recovery can
delay its next scheduled operation; overdue operations catch up without overlap
inside that lane. This is bounded, paced traffic, not an open-loop saturation test.
All fifty lanes participate throughout the mixed phase; instantaneous in-flight
concurrency varies with latency and the schedule.

The sequence is two minutes of Chat-only control, thirty minutes mixed, then two
minutes Chat-only control. Both controls retain the same thirty Chat Users,
five-second pacing, response size and service wiring as mixed traffic. Workers
remain alive in controls. The controls are sequential and unrandomized, and the
database grows during the experiment; the comparison is descriptive, not a causal
isolation of durable overhead.

Each operation starts a fresh Chat outside the timed execution. Agent fixtures
clear the pending ordinary generation, then use `agent.Start`; durable fixtures
also use `PrepareDurable`. Fixture/setup time and waiting for the User lane are
excluded from execution latency but included in whole-phase throughput and host
resource consumption. Synthetic Pro Credits are replenished by deleting only
that fixture User's usage counter every fifty iterations (and at phase entry),
outside execution timing. This intentionally avoids the 100-Credit allowance;
normal completion claims, persistence and per-mutation Credit charging still run.
This experiment does not validate Credit entitlement exhaustion or paid billing.

Ordinary Chat uses `chat.Completion.Prepare` through final persisted completion,
with the normal OpenAI adapter calling `ai/mockllm` over local HTTP. Configuration:
300 ms TTFT, 20 ms token gaps, exactly 80 mock tokens, no jitter or injected errors.
This matches the existing `loadtest`/cutover methodology at a fixed response size.
Title inference is disabled. Timing includes preparation/claim and persistence;
HTTP user authentication, public transport/SSE framing and browser rendering are
excluded. First-token time is the first normalized `chat.Event{Kind:"token"}`.

Both agent classes normally use scenario `one`: model, one mock read, model/final.
Each model invocation waits 200 ms and respects cancellation. Request-owned
latency includes `Execute`/claim through publication. Durable latency includes
`StartAgentRun` through successful workflow closure, including task queueing and
recovery. A successful Temporal closure alone is not treated as task success:
the harness reads the authoritative agent status and verifies publications/tools.
First-tool time is the first database tool **reservation**, not external completion.
It subtracts a host timestamp from a database timestamp, so small host/VM clock
offsets can affect that approximate measure. End-to-end durations use the host's
monotonic clock; Temporal activity intervals use server history timestamps.
After timing, every durable history is parsed with the prior baseline's parser;
raw per-activity queue time, execution time and attempt number are retained.
Queue time is scheduled-to-started; execution is started-to-completed. Ordinary
Chat/request-owned runs have no Temporal queue: queue wait is inapplicable.
For retried activities, scheduled-to-started can include heartbeat timeout and
retry backoff before the final recorded start; it is not pure queue congestion.

Percentiles use nearest rank (`ceil(p*N)`), matching the previous baseline.
Per-class throughput is completed operations divided by the whole phase's wall
time, including final drain. Errors include transport/execution errors and
non-succeeded terminal agent outcomes; denied/expired approvals that produce
explicit tool results and then succeed are not execution errors.

## Failure and approval schedule

Two separate subprocess workers have independent pools and services. Production
defaults apply: sixteen activity slots and eight workflow-task slots per process.
Worker stop grace is 100 ms, deliberately short. One continuous worker remains
alive for the entire run so restarts cannot hide its resource growth. The second
is stopped every two minutes during mixed traffic, alternating stdin-EOF graceful
cancellation and real `TerminateProcess`/hard kill, then replaced with the same
database/task queue. A restart can hit an idle worker; there is no claim that every
restart interrupts a model call or a write. Long tails depend on heartbeat recovery
(30-second heartbeat timeout in the current code).

Every tenth durable operation per lane uses `agent.WriteConfig`, giving one gated
write per ten durable runs (one per twenty agent runs overall). Decisions rotate
approve/deny/expire across lanes and write rounds. Approval polling is every 20 ms.
Approve and deny call `DecideApproval`, followed by the normal Temporal signal.
Expiry moves the pending row's `expires_at` into the past in the disposable test
database, then signals dispatch to exercise the production expiry guard. It does
not wait five minutes and does not demonstrate expiry-timer wakeup without a signal.

The mock backend lives in the parent, independently of worker restarts. Its
execution-key ledger returns the same result on every repeated key, counts calls
and unique effects, and is checked against consumed approvals and completed tool
execution identities. Denied/expired approvals must not produce backend effects.
Final database assertions cover all runs terminal, one assistant publication per
success, one completed tool per successful scenario, no duplicate completed
`(run, invocation, provider_call)` identities, no pending approvals and complete
ordinary Chat generations. These are local mock-effect guarantees, not real
connector exactly-once guarantees.

## Resource and comparison gates

Parent and worker samples record goroutines, live heap after a forced GC, and
pool connections every thirty seconds. GC pauses are included in workload times.
Parent samples also record all open connections for the disposable database,
database size and Temporal workflow/activity task-queue approximate backlog using
`DescribeTaskQueue(ReportStats:true)`. Approximate backlog is sampled, not a
high-water mark; sticky workflow queues, in-flight activities, retry timers and
pending approvals are not represented by the normal queue's backlog count.
Thirty-second runtime samples can align with quiet portions of the five-second
lane schedule, so their maxima do not establish instantaneous peak resource use.
The independently timed Docker/OS samples and every completed activity's queue
wait provide additional observations, without removing this sampling limitation.

The runner samples per-PID cumulative CPU time, working set, private bytes and
thread count plus shared PostgreSQL/Temporal `docker stats` roughly every thirty
seconds (Docker sampling overhead lengthens that interval). CPU deltas are divided
by elapsed wall time; 100% means one logical CPU. Container CPU/RAM include other
clients and cannot be attributed solely to this test. PostgreSQL storage and
Temporal history naturally grow because the fixture retains all completed tasks;
storage growth is reported separately from a runtime memory/connection leak.

Before the long run, the analyzer's engineering gates were fixed as follows:

- At least 1,800 scheduled mixed seconds, fifty distinct Users and repeated worker
  restarts; all correctness/approval assertions pass and zero execution errors.
- Ignore the first two mixed minutes for resource warm-up. Require at least eighteen
  samples. Compare medians of the first and last thirds, and medians of six sequential
  windows. Budgets: +40 goroutines, +16 MiB parent live heap, +32 MiB continuous-worker
  live heap, +8 pool/database connections and +10 queued tasks. Fail for drift above
  a budget, or six strictly increasing window medians with total drift above a
  quarter of that budget. This asserts absence of material sustained monotonic
  growth at the sampling resolution; it does not prove absence of every leak.
- Mixed Chat p95 and p99 must be within +20% of the mean of the corresponding
  before/after control percentiles to call latency “not materially degraded” for
  this fixture. This is an explicitly local comparison threshold, not an accepted
  product SLO. The raw before/mixed/after values must still be reported honestly.

Tests for the analyzer cover nearest-rank percentiles, empty distributions,
stable sawtooth resources, an obvious ramp, a slower monotonic ramp and refusal of
short resource evidence.

## Results

**Correctness and the local Chat comparison passed; overall resource stability
failed because connection drift exceeded the preselected bounds.** The analyzer
intentionally exits nonzero and preserves that failure. The Go workload test
passed its terminal/publication/tool/approval assertions. No production capacity
or complete AH8.3 qualification is claimed.

Mixed traffic ran from **18:55:24.145 to 19:25:26.750 UTC**, **1,802.577 seconds**
including drain. Fifteen worker restarts completed: eight graceful stops and
seven process kills. All fifty Users participated; 18,000 mixed operations
completed at **9.986 operations/s** aggregate. With both Chat controls, the raw
evidence contains 19,440 operations. The full Go test took 2,043.38 seconds.

### Per-class latency and success

Execution latency in milliseconds; nearest-rank percentiles. Throughput includes
the whole mixed phase and final drain.

| Class               |      N |      p50 |      p95 |      p99 |   Maximum | Operations/s | Errors |
| ------------------- | -----: | -------: | -------: | -------: | --------: | -----------: | -----: |
| Ordinary Chat       | 10,800 | 1920.286 | 1961.314 | 2058.415 |  2533.209 |        5.991 |      0 |
| Request-owned agent |  3,600 |  446.874 |  536.833 |  796.275 |  1999.627 |        1.997 |      0 |
| Durable agent       |  3,600 |  674.822 |  890.080 | 2676.713 | 32783.504 |        1.997 |      0 |

All **7,200/7,200 agent runs succeeded and were terminal**, with exactly one
assistant publication and one completed tool per successful run. Duplicate
completed tool identities: **0**. Invalid/incomplete ordinary Chat completions:
**0**. Pending approvals at completion: **0**. Approvals: **120 consumed,
120 denied, 120 expired**. The independent backend ledger recorded **120 calls,
120 unique approved effects, zero repeated calls and zero denied/expired effects**.

| Mixed first event                    |      N |  p50 ms |  p95 ms |  p99 ms |
| ------------------------------------ | -----: | ------: | ------: | ------: |
| Chat first token                     | 10,800 | 303.594 | 309.417 | 357.077 |
| Request-owned first tool reservation |  3,600 | 227.674 | 269.502 | 428.066 |
| Durable first tool reservation       |  3,600 | 357.891 | 506.633 | 786.002 |

The durable maximum of 32.784 seconds shows why median/p95 alone are insufficient
for worker-loss operation. Queue/retry accounting below includes recovery waits;
it does not imply a 32-second normal task-queue backlog.

### Ordinary Chat comparison

Each control has 720 completions from the same thirty Chat Users. Values are ms.

| Percentile |   Before |    Mixed |    After | Mixed vs mean of controls |
| ---------- | -------: | -------: | -------: | ------------------------: |
| p50        | 1922.524 | 1920.286 | 1920.368 |                    -0.06% |
| p95        | 1949.841 | 1961.314 | 1936.014 |                    +0.95% |
| p99        | 2275.925 | 2058.415 | 2140.763 |                    -6.79% |

**Ordinary Chat completion latency was not materially degraded under this local
fixture's +20% tail threshold.** The controls are small, sequential and affected
by shared-host activity: the lower mixed p99 is not evidence that durable load
improves Chat. First-token p99 was 339.848 / 357.077 / 308.628 ms before/mixed/after,
about +10.13% versus the control mean; that increase is retained explicitly.

### Durable activity timing

Only completed activity records selected by the reused baseline parser are
included. Retry counts are completed activities whose final attempt is greater
than one; they are not a count of every failed/timed-out attempt.

| Activity |     N | Queue p50/p95/p99 ms  | Queue maximum ms | Execution p50/p95/p99 ms    | Completed on retry |
| -------- | ----: | --------------------- | ---------------: | --------------------------- | -----------------: |
| claim    | 3,600 | 0.025 / 0.043 / 0.077 |        16007.213 | 16.218 / 47.979 / 76.630    |                  2 |
| step     | 7,199 | 0.028 / 0.054 / 0.134 |        32006.734 | 221.325 / 274.430 / 420.051 |                 25 |
| dispatch | 3,960 | 0.025 / 0.047 / 0.124 |         2058.780 | 35.924 / 70.847 / 179.284   |                  4 |

One dispatch record has a **-1.153 ms** history-derived execution interval. It is
preserved unchanged in raw data rather than clamped to zero. The source of that
timestamp/parser anomaly is unresolved; these are approximate server-history
intervals, not precise CPU timings. It does not affect host-monotonic end-to-end
latency or the database correctness assertions. Do not use the small activity
intervals to claim sub-millisecond production scheduling guarantees.

### Resource stability: failed connection gate

After the two-minute warm-up, the parent has 57 samples and the continuous worker 56. Early/late values are the first/last-third medians.

| Resource                              |  Early |   Late |  Drift | Gate                         |
| ------------------------------------- | -----: | -----: | -----: | ---------------------------- |
| Parent goroutines                     |     90 |     90 |      0 | pass                         |
| Continuous-worker goroutines          |     44 |     44 |      0 | pass                         |
| Parent live heap MiB                  | 13.858 | 16.590 | +2.732 | pass within stated tolerance |
| Continuous-worker live heap MiB       | 12.588 | 12.067 | -0.522 | pass                         |
| Parent pool connections               |      9 |     20 |    +11 | **fail**, budget +8          |
| Continuous-worker pool connections    |      4 |      6 |     +2 | pass                         |
| All test-database connections         |     16 |     29 |    +13 | **fail**, budget +8          |
| Workflow/activity approximate backlog |  0 / 0 |  0 / 0 |  0 / 0 | pass at sampling resolution  |

The connection windows plateaued late (parent medians 9, 9, 15, 20, 20, 20;
all-DB medians 15, 16, 22, 29, 29, 29). That supports bounded pool expansion
as a hypothesis, not a passed resource-stability assertion or proof of a leak.
Parent heap's six window medians did increase by a small amount; the analyzer's
preselected noise budget permits it. The parent retains worker stdout buffers
until cleanup (826,380 bytes of exported worker logs), so it is not a clean
production-process heap profile. No assertion of literally zero memory growth
is made. The continuously running worker's heap and goroutines showed no sustained
monotonic growth above the defined tolerance.

Database size increased from **10.396 to 65.802 MiB**, retaining all task records.
The database was dropped after verification. Temporal dev histories are retained
in the shared in-memory server; no server cleanup/restart was performed.

### CPU and OS memory

Mixed-phase samples; CPU percentages use one logical CPU as 100%. Per-process CPU
uses successive samples of the same PID; gaps across worker replacements are
excluded. Container statistics include other worktrees and clients.

| Process/service                                          | CPU p50 / p95 % | Sampled working set or container memory p50 / maximum MiB |
| -------------------------------------------------------- | --------------: | --------------------------------------------------------: |
| Parent load process + Chat/request services/mock servers |   16.17 / 18.54 |                                             77.02 / 84.76 |
| Continuous worker                                        |     2.70 / 3.53 |                                             63.43 / 68.02 |
| Restarted workers                                        |     2.81 / 3.81 |                                             61.33 / 67.25 |
| Shared PostgreSQL container                              |   10.06 / 37.91 |                                           288.10 / 344.40 |
| Shared Temporal container                                |    5.77 / 43.00 |                                           780.50 / 907.00 |

The PostgreSQL sampled CPU maximum was 252.59% and Temporal 80.82%; those spikes
cannot be attributed solely to this workload. Before/after phase distributions,
per-PID private memory, all worker lifetime samples and every resource gate are
included in [analysis.json](raw/ah8-mixed-soak/analysis.json).

## Limits and operational follow-up

No production optimization or capacity limit is proposed from this single paced
local run. The only demonstrated envelope is the recorded fixture/configuration
on this shared host. Code Mode, sandbox cold/warm provisioning, real inference,
R2/artifact cleanup, slow SSE observers, cross-process clock skew, billing/duplicate
charge liability and production provider/storage/connector outages are excluded.
The existing AH7 proxy-outage tests provide separate database/Temporal recovery
regression coverage; they are not a combined long-duration outage matrix.

The full #118/#120 release, representative workload, resource/spend ceiling,
accepted SLO, alert delivery, rollback exercise and #119 before/after optimization
gates remain open. Production follow-up should use persistent Temporal, an
isolated representative environment, real resource ceilings, authorization-aware
per-User admission/fairness evidence and reviewed costs before any capacity claim.

The during-soak [connection diagnostic](raw/ah8-mixed-soak/connection-diagnostic.txt)
found idle sessions rather than blocked transactions. `database.Open` passes the
connection string to pgxpool without an explicit pool policy; the pinned pgx
5.13.0 defaults are a maximum of `max(4, runtime.NumCPU())` (24 on this host) per
process and a 30-minute idle timeout. Per-process default pool expansion can
therefore consume an increasing share of a shared database's connection budget
throughout this 30-minute test. This is a capacity/configuration follow-up, not
proof of an unbounded connection leak. An explicit per-replica pool budget and a
longer steady-state control should be evaluated by the production owner before
making a stability or scale-out claim. No production configuration is changed here.

For worker loss, restore a worker on the same queue and inspect authoritative run
state before retrying a task. A workflow closing is not sufficient evidence of
success. If a run is terminal `incomplete/invocation_unknown`, use the AH7 runbook;
do not assume zero provider liability or blindly repeat an uncertain external
write. Disable durable admission if recovery/correctness gates fail; continue
ordinary Chat through its existing request-owned completion path. This report
does not claim those production alert/rollback actions were exercised.

## Validation

`npm run format`, `npm run format:check`, `npm run lint`, `npm run typecheck`,
the seven loadtest/analyzer tests and `npm run check:db --workspace @lambda/api`
passed. The feature regression command passed against the real local services:

```powershell
$env:TEST_DATABASE_URL = 'postgres://lambda:lambda@localhost:55433/lambda?sslmode=disable'
$env:TEST_TEMPORAL_ADDRESS = 'localhost:57233'
$env:TEST_TEMPORAL_NAMESPACE = 'lambda-test'
$env:LAMBDA_E2B_CODE_SMOKE = '0'
$env:LAMBDA_AGENT_MODEL_EVAL = '0'
$env:LAMBDA_AGENT_STRONGER_EVAL = '0'
$env:LAMBDA_GH_MCP_SMOKE = '0'
# MIXED_SOAK and DURABLE_BENCH are unset for regressions.
Push-Location apps/api
go test ./internal/agent ./internal/durable ./internal/chat -count=1 -timeout 10m
Pop-Location
```

Package times: agent 69.734 s, durable 18.491 s, Chat 33.786 s. The 30-minute Go
workload test passed; **the evidence analyzer exits 1 intentionally because the
resource-stability assertion fails**. That failure is not waived. HTTP contracts
and generated SQL sources are unchanged; API-client regeneration is inapplicable.
No paid/live-provider, E2B, full browser E2E, production HA or race-detector claim
is made by this slice.

Raw index: [operations with per-run activities](raw/ah8-mixed-soak/operations.jsonl),
[latency/connection comparison chart](raw/ah8-mixed-soak/comparison.html),
[runtime/backlog samples](raw/ah8-mixed-soak/resources.jsonl),
[continuous worker](raw/ah8-mixed-soak/worker-stable.jsonl),
[OS/container samples](raw/ah8-mixed-soak/host-resources.jsonl),
[correctness verification](raw/ah8-mixed-soak/verification.json),
[independent write ledger](raw/ah8-mixed-soak/write-ledger.json),
[configuration](raw/ah8-mixed-soak/mixed-config.json),
[service versions](raw/ah8-mixed-soak/service-versions.json),
[workload console](raw/ah8-mixed-soak/measurements.log),
[regressions](raw/ah8-mixed-soak/regressions.log),
[analysis](raw/ah8-mixed-soak/analysis.json). The same directory retains all restart
worker samples/logs, phase timings, zero Go exit status and check logs.
