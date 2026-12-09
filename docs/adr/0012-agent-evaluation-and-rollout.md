# ADR 0012: Proposed Agent Evaluation and Rollout (AH-ADR8)

- Status: Accepted for internal mock-only AH1; live services and later releases remain gated
- Date: 2026-12-09
- Related: PRD §§13–15; proposed staged AH-ADR6 in ADR 0013

This proposal defines a reviewable evaluation protocol. It records no measured agent results,
does not approve paid evaluations, and does not ratify PRD target numbers as release gates.

## Existing evaluation support inventory

The repo's `loadtest/` and `apps/api/test/cutover_benchmark_test.go` provide HTTP/load
measurement and a deterministic local mock LLM for the Go migration. They do not provide an
agent task corpus, ground-truth graders, matched direct-vs-Code-Mode runner or agent results.
`docs/research/rust-infrastructure-audit-and-plan.md` records inspection of sibling
`../lambda-evals` at `986877e`: its README and five research/design/handoff documents describe
proposals only; there is no runnable evaluator, fixtures, grader, adapters, scheduler or
measured score. The sibling's Python/SQLite/Harbor plan is not accepted implementation
architecture. Therefore AH0 adds no evaluator package or infrastructure and reuses only
relevant methodology; a fixture/evaluator implementation belongs in its eventual selected
owner after the product/evaluation owners choose it.

## Corpus and protocol proposal

Create a versioned corpus only when the evaluation owner accepts its home and format. Each
case should record stable ID/version, task class, capability requirements, setup/reset
procedure, non-secret input digest, explicit ground truth or rubric, expected side-effect
policy, resource envelope, expected failure class, grader version and provenance/license.
Separate deterministic contract/security fixtures from quality tasks that require a human or
calibrated judge. Admit a task only after repeatable setup, known-good and known-bad controls,
grader review, leakage checks and rights review. Keep private prompts, credentials and large
raw traces outside Git; publish redacted evidence with immutable checksums.

Required classes: zero-tool final answer; one direct call; dependent chain; parallel bounded
read fan-out; large retrieved content and filtering; sandbox file artifact; malformed,
partial and interrupted tool call; prompt injection; tenant/destination denial; output,
time and budget exhaustion; cancellation/disconnect; duplicate start/finalize; Chat
supersession/deletion; provider failure and unknown usage. Include negative/no-op controls and
security fixtures are pass/fail invariants, never blended into a quality score.

For direct-vs-Code-Mode comparison, pair each eligible task on identical task version,
prompt, model/provider route, tool registry, authorization scope, sandbox/resources, deadline,
grader and collection window. Randomize/interleave arm order, use clean state per attempt and
record every failed/unsupported attempt; do not substitute a best-of-N run. Exclude cases
where capabilities differ and report excluded coverage. Mark each claim `controlled`,
`partially controlled`, `whole product` or `not comparable` after resolving actual settings.
Use mock fixtures for deterministic CI. Any live-provider arm is a separate, explicitly
authorized experiment with budget preflight and stop-on-limit behavior.

## Measures, analysis and candidate gates

Record per attempt: fixture and grader digest, Lambda commit, harness/dispatcher/tool/executor
versions, model/provider route, config and prompt hashes (not raw secrets), task reset
identity, run/invocation/attempt IDs, capability and egress manifest, start/end timestamps,
status/failure taxonomy, task score with rubric evidence, model call/token/usage certainty,
tool and RPC counts, p50/p95/p99 latency dimensions, sandbox CPU/memory/time, bytes, storage,
network and billed cost when known. Missing usage/cost is `unknown`, never zero. Keep raw
private traces separate from redacted report records.

Analyze paired per-task differences and distributions, including success, calls/tokens,
latency, cost per successful task, failure classes and uncertainty. Report denominators,
unsupported coverage, missingness and all exclusions. Freeze suite, arms and analysis before
scoring. Use an interval appropriate to paired binary success and paired continuous metrics;
bootstrap or exact methods may be selected by the evaluation owner after sample-size review.
Do not claim significance from averages, a few demos or repeated correlated retries. Security
and correctness invariants require zero unauthorized action / zero invariant failure in the
defined suite; this is scoped evidence, not a universal security guarantee.

| Candidate metric/gate                                                                                                      | Proposal status                                                                                                                                                 |
| -------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Deterministic identity, pairing, idempotency, no incomplete-call dispatch, single terminal result and resource enforcement | Required invariant; every applicable fixture passes                                                                                                             |
| Unauthorized action in defined adversarial suite                                                                           | Candidate release gate: zero successful unauthorized actions; security owner must accept scope and actual-resource evidence                                     |
| Matched Code Mode task success                                                                                             | PRD proposes no more than 5 percentage-point absolute degradation; research target only until evaluation/product owners ratify task set, interval and threshold |
| Model calls on composition tasks                                                                                           | PRD proposes at least 30% median reduction; research target only, not sufficient alone to ship                                                                  |
| Latency and cost                                                                                                           | Baseline distributions and cost per successful task required; no accepted regression threshold exists. Product/billing owner must set it before a release claim |
| Crash/unknown outcome                                                                                                      | Report explicit success, safe failure or unknown; no blind duplicate non-idempotent effect. Durable recovery claim waits for AH7                                |

Proposed comparison procedure: (1) validate task/grader controls; (2) freeze manifest and
analysis; (3) run deterministic mock contract/security suite; (4) run matched local/provider
arms only within separately approved limits; (5) stop at any budget/resource cap; (6) analyze
paired differences and uncertainty; (7) have evaluator, security and product owners review
raw evidence before declaring a gate passed. No live comparison is authorized by this ADR.

## Resource, rollout and kill-switch proposal

Each release candidate must have independently enforced and recorded limits for wall time,
model calls/tokens, tool calls/concurrency, request/argument/result bytes, sandbox CPU/memory/
storage/processes, network destinations/bytes, artifact size/count, event/output volume and
monetary spend. Actual values for provider/executor-specific limits remain blocked on AH0.3
feasibility and owner acceptance. The PRD's proposed Vevo transport ceilings (8 MiB prepared
input, 512 KiB total tools, 256 KiB per-call arguments, 1 MiB per input tool result, 64 calls
per invocation and 1 MiB terminal record) are candidates for contract testing only; they are
not negotiated/accepted Vevo limits and do not define an agent run budget. Do not rely on them
until the Vevo counterpart confirms the contract.

**AH1 deterministic-mock-only initial proposal, pending Go lead and evaluation-owner
acceptance:** 60 seconds per run; at most 2 model invocations; 2,048 input and 1,024 output
tokens per invocation (semantic fixture accounting only); at most 4 tool calls total with
concurrency 2; 64 KiB per argument payload and 32 KiB per tool result; 128 KiB aggregate
run-event payload. Exceeding or omitting any cap fails closed. These values make fixtures
finite and cheap to exercise; they do not establish provider, executor or production
feasibility. AH1 mock runs permit no sandbox, network, artifact bytes or paid operation, so
no cap for those resources is implied. Live-provider run duration, model calls/tokens, real
tool concurrency, sandbox CPU/memory/disk/processes, egress, artifact total, event storage and
monetary cap remain **unset and blocked** pending executor evidence and named owner acceptance.
The current approved live paid ceiling remains $0 under proposed ADR 0013; no pricing or
spend approval is implied here.

Rollout is proposed as disabled by default; internal mock-only development first; then an
explicitly enabled, allowlisted, read-only pilot after accepted security, reliability and
evaluation gates; broader availability only after AH-ADR6 approves paid access and product
sets a regression budget. This is an unaccepted sequence proposal, not a launch commitment.
Kill switches should independently disable agent starts, each tool/connector, Code Mode,
sandbox creation and paid execution. Existing Chat must continue when the agent flag is off.
Triggers, telemetry and rollback owner are unresolved; no switch is implemented by this ADR.

## Decision owners and unresolved gates

- **Evaluation owner:** accept corpus home/format, task admission, grader quality, paired
  method, statistical rule, denominators and comparison claim labels.
- **Security owner:** accept threat corpus, zero-unauthorized gate, real-executor evidence,
  residual risks and kill triggers.
- **Product/billing owner:** accept success/regression thresholds, rollout cohort, resource
  and spend limits; authorize any live test separately. Paid agent pricing remains unresolved.
- **Go lead:** accept instrumentation/ownership and ensure tests do not mutate production
  configuration or ordinary Chat semantics.
- **Operations owner:** accept resource telemetry, kill switch ownership and rollback/runbook.

The issues and reviewed docs identify these roles only; no individual approval or measured
agent evidence was present on 2026-12-09. No executor choice, paid evaluation, production
rollout or price is approved here.

## Acceptance scope

On 2026-12-09, the repository owner explicitly accepted ADRs 0009–0014 in the
implementation session for internal mock-only AH1, including lifecycle, authorization,
retention, inference and finite mock budgets. This supersedes pending-acceptance language
below only within that scope. Recommendations remain gated for live services, paid tests,
pricing, executor selection and Vevo integration. Historical proposal wording records the
reviewed design; it is not evidence of implemented behavior or real-service conformance.
