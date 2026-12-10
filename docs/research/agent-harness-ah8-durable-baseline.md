# AH8: local Temporal durable-run baseline

- Date: 2026-12-10. Issue: [#118](https://github.com/Glioh/lambda/issues/118).
- Branch: `bench/ah8-durable-v2`, based on `origin/feat/ah-durable-temporal`
  `6d16c091fd5c2101662c3c6a5a07a72dbb206bbb`.
- Contract: [ADR 0017](../adr/0017-temporal-durable-activity-contract.md),
  [architecture](../../apps/api/ARCHITECTURE.md#durable-runs-and-the-job-queue-adr-0017),
  [AH7 recovery evidence](agent-harness-ah7-durable.md).
- Changes: new test files and this report/raw evidence only. No production code changes.
- External spend: $0. Scripted deterministic models and an in-memory mock ticket backend;
  no real model, connector, E2B, cloud storage or paid service.

This is an explicitly requested synthetic engineering baseline. It does not close #118's
representative mixed-workload, release/SLO selection, production-capacity or cost gates. Ordinary
Chat, Code Mode, real inference, sandbox provisioning, billing and external write systems are
excluded, rather than assigned zero resource cost. The full issue remains open.

## Machine and services

Windows 11 Home 10.0.26200, Intel Core i7-13700F (16 cores, 24 logical processors),
34,055,766,016 bytes physical RAM (31.72 GiB), Go 1.27.4 windows/amd64, Node 24.13.0.
Docker Desktop Linux VM: 24 CPUs, 16,615,895,040 bytes RAM (15.47 GiB).
Docker client/server 29.1.3. PostgreSQL 17.12 (image `postgres:17`);
Temporal CLI image `temporalio/temporal:1.10.2`,
server version 1.32.3 per ADR 0017; Go SDK 1.53.0 and API protos 1.64.4.
[Machine capture](raw/ah8-durable/machine.json) includes exact versions, other running containers,
source commit and SHA-256 hashes of both benchmark files.

The Temporal dev server uses in-memory persistence. Its history disappears on restart. The
PostgreSQL container and Docker/Windows host are shared with other worktrees and unrelated local
containers. Each top-level test creates/migrates/drops its own database and uses a unique task queue;
the durable runs within that test share its database. There is no server restart or fault injection
against shared PostgreSQL or Temporal. These numbers describe this machine at this time, not a
production operating envelope or an isolated saturation benchmark. The final matrix was run after
dependency installation and required checks completed, without another heavy command launched by
this agent during measurement; unrelated host activity remains uncontrolled.

## Reproduction

From the repository root in PowerShell, with Go, Node 24, npm and Docker available:

```powershell
git fetch origin
git checkout -B bench/ah8-durable-v2 origin/feat/ah-durable-temporal
# The recorded source head was 6d16c091fd5c2101662c3c6a5a07a72dbb206bbb.
# To reproduce this exact implementation later, check out the published benchmark commit.
docker compose -f apps/api/compose.yaml up -d --wait
npm ci
npm run format
npm run format:check
npm run lint
npm run typecheck

$env:TEST_DATABASE_URL = 'postgres://lambda:lambda@localhost:55433/lambda?sslmode=disable'
$env:TEST_TEMPORAL_ADDRESS = 'localhost:57233'
$env:TEST_TEMPORAL_NAMESPACE = 'lambda-test'
$env:DURABLE_BENCH = '1'
$env:DURABLE_BENCH_OUT = Join-Path (Get-Location) 'docs/research/raw/ah8-durable'
Push-Location apps/api
go test ./internal/durable -count=1 -run '^TestDurableBaseline' -v -timeout 30m
Pop-Location
```

`DURABLE_BENCH=1`, `TEST_TEMPORAL_ADDRESS` and `TEST_DATABASE_URL` opt in to the real-service
measurements. With no opt-in, the benchmark integration tests skip; the percentile self-check runs.
`DURABLE_BENCH_OUT` must name the raw-evidence output directory. No environment files are loaded
by these commands. Rerunning the measurements overwrites JSON output in that directory.

The existing feature regression command is:

```powershell
Remove-Item Env:DURABLE_BENCH -ErrorAction SilentlyContinue
Push-Location apps/api
go test ./internal/agent ./internal/durable -count=1 -timeout 10m
Pop-Location
```

The first exploratory sweep used `49dd769` while the requested branch collision was being resolved.
After the owner selected `bench/ah8-durable-v2` and `6d16c09`, that sweep was stopped and its output
preserved outside the repository. Every result below comes from a fresh complete sweep on `6d16c09`.

## Measurement definitions

[`bench_test.go`](../../apps/api/internal/durable/bench_test.go) compares `agent.Execute` with
`StartAgentRun` through a successful `GetWorkflow(...).Get`. Timing begins after User, Project
Workspace, Chat, run and durable preparation have committed. Request-owned timing includes its
execution claim; durable timing includes workflow admission, claim, model/dispatch activities,
publication and workflow closure. These are service-level times: HTTP auth, request transport,
browser/SSE, start/setup and the eventual status assertion are excluded. Both paths use the same
request, scripted model, database owner services and publication logic.

`zero` is one final model invocation and no tools. `one` is a model invocation, one mock read,
then a final model invocation. `batch` requests two reads in its first invocation, then answers in
the second. Injected latency is per model invocation: 0 or 200 ms, therefore 0/200 ms for `zero`
and 0/400 ms total for `one`/`batch`. Cancellation interrupts the injected wait.

Each latency cell contains 50 measured sequential runs after three warm-ups. The order is fixed:
0 ms then 200 ms; zero, one, batch; request-owned then durable. It is not randomized or paired,
so differences of cell medians are descriptive, not a causal estimate. Percentiles use nearest
rank (`ceil(p*N)`); with N=50, p99 is the maximum sample. Individual samples retain execution
order in raw JSON. This small sample cannot establish a production tail SLO.

Throughput uses `one`, 64 pre-created durable runs per cell, a completed warm-up on the queue,
closed-loop concurrency 1/8/32, and one/two separate worker processes with separate connections,
pools and owner services. Workers use production defaults: 16 activity slots and eight workflow
task slots per process; stop grace is 100 ms in subprocesses. Rate is completed runs divided by
wall time for the whole 64-run cell. Per-run timing begins after a concurrency slot is acquired.
This includes queue wait inside a workflow, but excludes waiting for the client slot. Startup,
database seeding, history reads and verification are outside the throughput window. This is a
fixed-workload comparison with drain time, not a long-running steady-state or overload test.

Activity queue wait is Temporal's activity-started timestamp minus activity-scheduled timestamp;
execution is activity-completed minus activity-started. These include RPC/server accounting and
owner PostgreSQL work. They do not isolate pure Temporal CPU overhead. Step execution also includes
the injected model wait. Payload size is `proto.Size` for each encoded `Payload` (metadata and
data); activity input size sums its argument payloads, result size sums result payloads. History
bytes sum `proto.Size(event)` for all events, excluding enclosing RPC framing, transport, indexes,
retention and storage-engine overhead. The history parser retains every measured activity, payload
size and full per-run byte/event total. No prompt or tool-result content is exported.

Approval samples begin immediately before `DecideApproval`, include its committed decision and
`SignalApproval`, and end when a separate PostgreSQL query observes a completed write-tool result.
The mock write response is durably recorded before that observation. A 2 ms polling delay plus DB
query/scheduling time makes this an upper-bound observation of commit visibility. Human think time,
waiting for the initial pending approval, and the final model invocation/publication are excluded.
All 50 approval runs must subsequently succeed and produce 50 distinct mock backend keys.

[`bench_recovery_test.go`](../../apps/api/internal/durable/bench_recovery_test.go) re-executes the Go
test binary as worker subprocesses. Failover waits for a real started model attempt, starts a
second worker process, and either closes the first worker's stdin (graceful cancellation) or
terminates it (`TerminateProcess` on Windows). Time runs from the stop/kill request until the
workflow closes. The survivor's cold startup is included. Each recovered run must succeed, publish
once and retain one unknown attempt. There are three samples per mode: p95/p99 are maxima, not
credible population tail estimates.

The soak pre-creates 200 independent User/Chat/run fixtures with a deterministic random mix of
zero/one/batch, concurrency eight and 200 ms per invocation. A separate chaos loop selects one of
two worker subprocesses for graceful stop or hard kill every random 1.5–3 seconds, at most eight
restarts, then starts its replacement. Seed 118 chooses the mix and fault schedule; OS scheduling
still decides which attempt is hit. Restarts can hit idle workers. Assertions cover every run:
terminal state, one assistant publication for each success, expected completed-tool count per
successful scenario, no duplicated completed `(run, invocation, provider_call)` identity, and no
more than one unknown attempt per step. Duplicate checks concern authoritative completed rows;
the built-in mock read backend has no independent external effect ledger. Real connector or
write-side exactly-once effects are not claimed.

## Results

All latency, throughput and approval runs succeeded; the separate repeated-loss probe intentionally ended incomplete. The best observed 64-run cell was **45.542 runs/s**, with 2 worker process(es), concurrency 32, and 0 ms/model invocation. The largest individual encoded history payload was **96 bytes**. No retry occurred in the measured sequential latency histories.

### Request-owned versus durable latency

All values below are milliseconds; N=50 per row.

| Model ms/invocation | Scenario | Mode    | p50     | p95      | p99      |
| ------------------- | -------- | ------- | ------- | -------- | -------- |
| 0                   | zero     | request | 14.921  | 17.721   | 19.676   |
| 0                   | zero     | durable | 159.587 | 218.777  | 244.294  |
| 0                   | one      | request | 32.696  | 37.315   | 37.865   |
| 0                   | one      | durable | 261.998 | 327.945  | 339.912  |
| 0                   | batch    | request | 52.616  | 61.824   | 64.531   |
| 0                   | batch    | durable | 251.051 | 311.235  | 328.176  |
| 200                 | zero     | request | 217.652 | 223.614  | 228.895  |
| 200                 | zero     | durable | 333.352 | 360.336  | 365.960  |
| 200                 | one      | request | 442.923 | 462.657  | 483.012  |
| 200                 | one      | durable | 655.581 | 829.644  | 2580.489 |
| 200                 | batch    | request | 469.240 | 1108.818 | 2254.752 |
| 200                 | batch    | durable | 633.238 | 655.523  | 679.616  |

Durable minus request-owned median, by cell (not paired samples):

| Model ms/invocation | Scenario | Median difference ms |
| ------------------- | -------- | -------------------- |
| 0                   | zero     | 144.666              |
| 0                   | one      | 229.303              |
| 0                   | batch    | 198.434              |
| 200                 | zero     | 115.699              |
| 200                 | one      | 212.657              |
| 200                 | batch    | 163.999              |

### Durable throughput

Scenario `one`; 64/64 successful runs in each row. Latencies are milliseconds.

| Model ms/invocation | Worker processes | Concurrency | Runs/s | Elapsed ms | p50      | p95      | p99      |
| ------------------- | ---------------- | ----------- | ------ | ---------- | -------- | -------- | -------- |
| 0                   | 1                | 1           | 3.494  | 18318.532  | 299.772  | 310.650  | 312.927  |
| 0                   | 1                | 8           | 16.589 | 3858.069   | 437.288  | 618.794  | 684.873  |
| 0                   | 1                | 32          | 31.709 | 2018.346   | 632.879  | 1659.157 | 1912.830 |
| 0                   | 2                | 1           | 3.465  | 18472.341  | 296.435  | 343.693  | 379.264  |
| 0                   | 2                | 8           | 18.105 | 3535.005   | 426.129  | 544.224  | 604.232  |
| 0                   | 2                | 32          | 45.542 | 1405.300   | 622.392  | 775.834  | 822.567  |
| 200                 | 1                | 1           | 1.600  | 40008.511  | 614.384  | 661.184  | 679.271  |
| 200                 | 1                | 8           | 8.929  | 7167.366   | 852.255  | 1003.226 | 1061.725 |
| 200                 | 1                | 32          | 20.178 | 3171.737   | 1291.346 | 1586.949 | 1932.304 |
| 200                 | 2                | 1           | 1.546  | 41397.764  | 642.566  | 692.593  | 734.319  |
| 200                 | 2                | 8           | 9.016  | 7098.679   | 827.737  | 949.177  | 1092.866 |
| 200                 | 2                | 32          | 26.537 | 2411.731   | 1029.383 | 1249.866 | 1290.206 |

These cells do not demonstrate an isolated scaling curve or maximum sustained capacity. Queueing and shared PostgreSQL/host contention can contribute to the rate and tails. Increasing workers or concurrency is not guaranteed to improve this small local workload.

### Per-activity timing and payloads

Times are milliseconds; byte ranges include encoded payload metadata. Step execution includes the model wait. Subtracting 200 ms from a 200 ms-model step gives an approximate owner/database/engine residual, not pure Temporal overhead. Each claim/dispatch distribution has 50 samples per cell; step has 50 for `zero` and 100 for `one`/`batch`.

| Model ms | Scenario | Activity | Queue p50/p95/p99     | Execution p50/p95/p99       | Input B | Result B |
| -------- | -------- | -------- | --------------------- | --------------------------- | ------- | -------- |
| 0        | zero     | claim    | 0.026 / 0.040 / 0.082 | 36.026 / 44.180 / 44.380    | 128–128 | 95–96    |
| 0        | zero     | step     | 0.032 / 0.058 / 0.079 | 35.804 / 43.195 / 45.217    | 118–118 | 92–92    |
| 0        | one      | claim    | 0.026 / 0.042 / 0.047 | 8.683 / 44.245 / 48.238     | 128–128 | 95–96    |
| 0        | one      | dispatch | 0.028 / 0.047 / 0.063 | 32.191 / 43.892 / 44.614    | 118–118 | 93–93    |
| 0        | one      | step     | 0.029 / 0.043 / 0.052 | 26.306 / 43.474 / 45.332    | 118–118 | 92–93    |
| 0        | batch    | claim    | 0.026 / 0.040 / 0.061 | 8.115 / 43.835 / 44.451     | 128–128 | 94–96    |
| 0        | batch    | dispatch | 0.028 / 0.045 / 0.047 | 41.333 / 50.037 / 82.348    | 118–118 | 93–93    |
| 0        | batch    | step     | 0.029 / 0.047 / 0.066 | 33.654 / 43.522 / 50.077    | 118–118 | 92–93    |
| 200      | zero     | claim    | 0.025 / 0.044 / 0.049 | 12.982 / 43.084 / 44.426    | 128–128 | 94–96    |
| 200      | zero     | step     | 0.032 / 0.047 / 0.054 | 219.573 / 227.239 / 232.901 | 118–118 | 92–92    |
| 200      | one      | claim    | 0.027 / 0.043 / 0.053 | 34.992 / 44.222 / 81.042    | 128–128 | 95–96    |
| 200      | one      | dispatch | 0.028 / 0.050 / 0.052 | 40.413 / 150.800 / 1910.133 | 118–118 | 93–93    |
| 200      | one      | step     | 0.030 / 0.047 / 0.062 | 223.370 / 268.487 / 297.889 | 118–118 | 92–93    |
| 200      | batch    | claim    | 0.025 / 0.047 / 0.051 | 7.651 / 44.100 / 46.837     | 128–128 | 95–96    |
| 200      | batch    | dispatch | 0.027 / 0.047 / 0.061 | 38.130 / 43.299 / 43.822    | 118–118 | 93–93    |
| 200      | batch    | step     | 0.029 / 0.050 / 0.060 | 216.408 / 223.708 / 243.782 | 118–118 | 92–93    |

History totals, excluding the RPC envelope and storage-engine/index overhead:

| Model ms | Scenario | Events/run | History B/run mean | History B range | Payload B/run mean | Largest payload B |
| -------- | -------- | ---------- | ------------------ | --------------- | ------------------ | ----------------- |
| 0        | zero     | 18–18      | 2499.820           | 2484–2505       | 507.840            | 96                |
| 0        | one      | 30–30      | 4321.900           | 4300–4331       | 929.860            | 96                |
| 0        | batch    | 30–30      | 4322.380           | 4298–4331       | 929.900            | 96                |
| 200      | zero     | 18–18      | 2499.520           | 2489–2505       | 507.880            | 96                |
| 200      | one      | 30–30      | 4321.880           | 4315–4331       | 929.840            | 96                |
| 200      | batch    | 30–30      | 4322.840           | 4317–4331       | 929.960            | 96                |

### Failover and approvals

Failover includes the replacement worker startup and a 200 ms successful model call. Values are milliseconds; the three raw failover samples per mode are retained below.

| Mode         | N   | p50       | p95/p99   | Raw stop-to-close ms            |
| ------------ | --- | --------- | --------- | ------------------------------- |
| graceful     | 3   | 2405.141  | 7270.192  | 2405.141, 7270.192, 2293.801    |
| process_kill | 3   | 32358.252 | 32362.433 | 32358.252, 32362.433, 32240.469 |

Approval decision → signal → committed tool-result visibility: **p50 69.448 ms, p95 119.611 ms, p99 126.651 ms**, N=50. All 50 runs succeeded and the mock backend retained 50 unique execution keys.

### Correctness soak

**200/200 succeeded and terminal**, 46.602 seconds execution window, 8 worker restarts (4 graceful, 4 hard kills), seed 118, concurrency 8, 200 ms/model invocation. Every successful run had exactly one assistant publication and the expected completed-tool count. Duplicate completed call identities: **0**. Total unknown attempts: **9**; maximum unknown attempts in one step: **1**. Soak p50/p95/p99: **702.316 / 2893.527 / 32710.853 ms**. The long tail includes heartbeat-based recovery.

This finite schedule passed the requested assertions; it does not prove a universal one-unknown invariant. The repeated-loss probe below is its concrete counterexample.

Raw evidence: [latency and all 300 measured histories](raw/ah8-durable/latency.json), [throughput](raw/ah8-durable/throughput.json), [failover](raw/ah8-durable/failover.json), [approval](raw/ah8-durable/approval.json), [soak](raw/ah8-durable/soak.json), [repeated loss](raw/ah8-durable/repeated-loss.json), [derived tables](raw/ah8-durable/analysis.json), [console output](raw/ah8-durable/measurements.log).

## Correctness and production follow-up

The measured durable median premium is 116–229 ms across these cells. Sequential activity
schedule-to-start medians are only 0.025–0.032 ms; they do not demonstrate an activity-queue
bottleneck at concurrency one. Owner/database work, workflow-task turnaround and RPC accounting
remain in the execution/end-to-end measurements. The 200 ms `one` cell's 2.58 s end-to-end maximum
coincides with a 1.91 s dispatch execution maximum, so tail attribution needs database and
workflow-task profiling, not a blanket claim that Temporal scheduling caused it. Increasing from
one to two workers at concurrency 32 improves observed throughput from 31.71 to 45.54 runs/s at
0 ms and 20.18 to 26.54 at 200 ms. This supports testing additional workers for this workload;
it does not select a production replica count or prove the database is saturated.

The separate repeated-loss probe deliberately interrupts both allowed model attempts of the same
step. The existing owner contract records both attempts unknown, refuses a third model invocation,
and terminates `incomplete/invocation_unknown`. This conflicts with a universal "unknown attempts
≤1 per step" requirement even if a particular soak passes it. It is honest uncertainty evidence,
not duplicate publication or successful recovery. The baseline tests preserve this behavior and
report it separately rather than weakening the soak assertion to succeeded runs only.

To enforce that bound for every run, production policy must avoid a second uncertain invocation
unless the first can be reconciled. Alternatively, explicitly accept up to two unknown attempts
for an incomplete run and retain the one-unknown bound for successful runs. That policy decision
and any production implementation are outside this tests-only branch. Do not erase the second
unknown record to make the metric pass.

No throughput tuning, heartbeat/retry change, schema change or production activation is included.
Review the actual configured activity timeouts in `durable/agent.go`: 30 s heartbeat timeout and
2 s initial retry explain the hard-kill recovery floor. ADR 0017's activity table still describes
different heartbeat/retry values and names than that implementation; this report uses the code.

## Validation and limitations

The final matrix passed in 556.147 s, including the percentile self-check. The subprocess helper
skips in the parent invocation and executes only in worker children. After measurement, these
checks passed from the repo root, in the required order: `npm run format`,
`npm run format:check`, `npm run lint` (Go: zero issues; web ESLint passed), and
`npm run typecheck` (Go vet/build and all TypeScript workspaces). The feature command above passed:
`internal/agent` 70.369 s and `internal/durable` 7.028 s, with real PostgreSQL/Temporal and no
benchmark opt-in. [Feature output](raw/ah8-durable/feature-tests.log),
[format output](raw/ah8-durable/format.log), [format check](raw/ah8-durable/format-check.log),
[lint](raw/ah8-durable/lint.log), [type checking](raw/ah8-durable/typecheck.log).

A race-detector availability probe (`go test -race ./internal/durable -run
'^TestDurableBaselineSummary$' -count=1`) could not run: `go: -race requires cgo; enable cgo by
setting CGO_ENABLED=1`. No C compiler is on PATH and no compiler was installed for this slice.
There is no race-detector coverage claim. [Probe output](raw/ah8-durable/race.log).
No HTTP contract changes were made, so API generation was not run. Production query/generated
files are unchanged; `npm run check:db --workspace @lambda/api` also checks the sqlc diff.

Aggregate resource consumption, CPU peaks, retained storage, cleanup cost, provider token usage and
monetary cost per real task were not measured. Local paid-service spend was zero; it is not a
claim of zero operating cost. Production Temporal persistence/HA, server/DB outages, cross-machine
clocks, long-duration leak detection, zombie processes ignoring cancellation, real paid retries,
approval expiry/revocation/load and actual external-write deduplication remain outside this slice.

## AH8.2 optimization 1: faster hard-kill failover (2026-12-10)

The baseline showed hard-kill failover dominated by the 30 s activity heartbeat timeout
(`3 × 10 s`), while graceful stops recovered in seconds. The agent activities now heartbeat every
2 s with an 8 s heartbeat timeout (`internal/durable/agent.go`). Activities that finish in under
2 s send no heartbeat, so short steps are unaffected; a long model call sends one heartbeat RPC
every 2 s (the SDK throttles further).

Re-measured with the same `TestDurableBaselineFailover` (N=3 per mode, includes replacement worker
cold start and a 200 ms model call):

| Mode         | Before p50 ms | After p50 ms | After max ms |
| ------------ | ------------- | ------------ | ------------ |
| graceful     | 2405          | 3543         | 8398         |
| process_kill | 32358         | 10435        | 12070        |

The throughput matrix was re-run as a regression check, but a separate 30-minute mixed soak was
running against the same PostgreSQL and Temporal at the same time. Concurrency-1 cells matched the
baseline (3.45 vs 3.49 runs/s at 0 ms); concurrency-32 cells were lower (33.9 vs 45.5 runs/s with
two workers) and are attributed to that contention, not the heartbeat change, which cannot affect
activities shorter than 2 s. A clean re-measurement on an idle host is still owed. Graceful-stop
samples are noisy at N=3.
