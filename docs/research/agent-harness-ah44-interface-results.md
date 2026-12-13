# AH4.4 interface corrections: collection results and qualification

Date: 2026-12-10. **The single authorized correction collection completed. Code Mode
passed all fifteen original tasks, including all five previously failing fan-outs.
AH4.4 qualification is still not met; production Code Mode remains disabled.**

Frozen candidate: `5cee5107c89190cc6a1a00df30f01912208f291f`; model
`gpt-4.1-2025-04-14`; delta-manifest SHA-256
`f3f04d006b8bd2575ec81d1c117479f2ea6877ea0893d9e56a436572f4eca28f`.
[Authorization, corrections and limits](agent-harness-ah44-interface-evaluation-plan.md) ·
[Raw report](raw/ah44-interface-evaluation/ah44-interface-public-v1.report.json) ·
[Collection log](raw/ah44-interface-evaluation/collection.log) ·
[Create-only claim](raw/ah44-interface-evaluation/ah44-interface-public-v1.claim.json) ·
[Analysis and checksums](raw/ah44-interface-evaluation/analysis.json) ·
[Reviewed synthetic response fixture](../../apps/api/internal/agent/testdata/ah44-interface-replay-v1.json).

## What changed

The previous stronger candidate left provider parallel function calls enabled while trusted
policy permitted only one Code Mode parent. All five fan-outs requested three parents.
This candidate sends `parallel_tool_calls=false` for the Code arm, retains direct parallel
reads, and exposes authorized read-tool input/output contracts in the Code Mode description.
Public tool metadata now spells out each operation's argument/result shape. The earlier
public find/cat basename correction is retained. Every nested call still passes trusted
authorization and admission; extra parent calls are not discarded or treated as success.

Original task corpus, user prompts, data, grader and execution limits remain unchanged.
Public-derived task prompts and grader also remain unchanged. These are interface/candidate
comparisons with the same model snapshot, not isolated causal estimates of each correction.
Provider non-determinism and the small corpus remain limitations. No additional paid
collection, automatic retry, limit relaxation or production promotion followed this run.

The local wire regression failed before the mapping correction and passed after it.
Authorized-contract, direct-parallel, schema-copy, find-to-cat, recorded response and
policy/bridge controls passed before inference. The first real VM executed the scripted
public code-search control successfully before any model call.

## Collection, accounting and cleanup

All nineteen pairs completed in **118.85 seconds**, using **88 non-retried model calls**
with final usage, **20 VM creates and 20 destroys** including the control, and no
accounting/cleanup stop. Every per-arm tagged cleanup listing was empty. Global provider
running/paused inventories before and after were HTTP200, empty and unpaginated.
The collection PASS means the bounded collection completed, not qualification.

This round's model upper estimate is **$0.400642**. The previous $0.378714 is charged
against the same $20 aggregate cap, producing **$0.779356 aggregate** with zero outstanding
liability. The raw report's `confirmed_model_cost_upper_micro_usd` is this aggregate;
subtract `prior_model_cost_upper_micro_usd` for this round. Observation costs contain
only current work. Input is conservatively priced uncached at $2/M, output at $8/M;
final usage releases each $2.103344 worst-case hold. Estimates are not invoices.

New full-timeout compute reservation is **$0.0186** for 20 x 30-second lifetimes at 31 micro-USD/s.
The retained historical reservation is $9.0186, including the previous twenty-VM cohort;
combined maximum reservation is **$9.0372**, below the existing cumulative $10 ceiling.
The durable thread confirmed zero real VMs and no concurrent allocations. Actual sandbox
billing, fee minima, taxes and historical invoice totals remain unknown; this reservation
policy is not a retrieved invoice or verified cash balance. Billed sandbox cost stays null.

## Comparison against preserved evidence

| Original fifteen-task corpus  | Original mini | Diagnostic mini | First stronger | Corrected interface |
| ----------------------------- | ------------: | --------------: | -------------: | ------------------: |
| Direct successes              |          5/15 |            5/15 |          13/15 |               13/15 |
| Code successes                |          2/15 |            3/15 |          10/15 |               15/15 |
| Jointly successful pairs      |             2 |               2 |              8 |                  13 |
| Matched median call reduction |            0% |              0% |             0% |                  0% |
| Model calls, both arms        |            59 |              57 |             65 |                  70 |

The separate four-pair public-derived slice moved from direct 3/4, Code 0/4 to
**direct 3/4, Code 3/4**. The failed pairs differ: the previous adapter path mismatch is
absent; direct statistics now reads successfully but computes a wrong standard deviation.
Code search remains a syntax failure, now TypeScript rather than the previous Python syntax.
This is a pinned BFCL read-only prefix adaptation, **not an official BFCL score**.
It does not establish benchmark-wide, general-coding or large-payload performance.

Earlier [original](agent-harness-ah44-pilot-results.md),
[diagnostic](agent-harness-ah44-diagnostic-results.md) and
[first stronger](agent-harness-ah44-stronger-results.md) reports/claims remain unchanged.
Old payload limitations remain; current traces do not recover original unrecorded mechanisms.

## Equivalent successful work

Only tasks that pass in both arms enter these tables. Current original matched set is
five filters, three chains (07,09,10) and all five fan-outs. Its thirteen pairs differ
from the previous stronger set of eight; do not compare their aggregate tokens as identical
cross-candidate work.

| Metric, thirteen original matched pairs |    Direct | Code Mode |
| --------------------------------------- | --------: | --------: |
| Model calls                             |        32 |        26 |
| Input tokens                            |   118,257 |    14,237 |
| Output tokens                           |     1,246 |     1,957 |
| Combined tokens                         |   119,503 |    16,194 |
| Sum of execution latency                |  29.490 s |  45.190 s |
| Model upper estimate                    | $0.246482 | $0.044130 |
| Sandbox billed cost                     |        $0 |   Unknown |

Code uses 18.75% fewer calls in aggregate, 86.45% fewer combined tokens and 82.10% lower
estimated model cost, with **53.24% higher execution latency** on this conditional matched
set. Median per-pair call reduction is 0%: filters and parallel direct fan-outs already need
two calls, just like Code Mode. The three jointly successful chains use 12 versus 6 calls,
giving 50% reduction on that narrower successful subset. Across the eight matched composition
tasks (three chains and five fan-outs), the median remains 0%. No failed task is retroactively
removed from the overall success denominator.

Latency isolation limitation: this harness uses local PostgreSQL. Subsequent coordination
confirmed that other local-only durable tests/soak work can load shared PostgreSQL/Temporal
containers, while allocating zero E2B VMs or paid services. Exact workload overlap with this
collection and its database contention were not measured. Concurrent local load is therefore
a possible latency confounder; the observed execution times include database work and must
not be attributed entirely to E2B, the model or the Code Mode interface. Alternating arm
order does not establish isolation. No contention adjustment or additional paid run was made.

All fifteen original attempts use 40 direct/30 Code model calls, 152,981/16,542 input tokens
and 1,460/2,302 output tokens. Estimated model cost is $0.317642/$0.051500 (direct/Code).
All-attempt p50 latency is 2.124/3.179 s and p95 is 3.531/4.906 s. Including failed work,
estimated model cost per success is $0.024434/$0.003434.

| Metric, two public matched pairs (city distance, log comparison) |      Direct |   Code Mode |
| ---------------------------------------------------------------- | ----------: | ----------: |
| Model calls                                                      |           5 |           4 |
| Input / output tokens                                            | 2,253 / 342 | 2,798 / 322 |
| Sum of execution latency                                         |     4.949 s |     6.311 s |
| Model upper estimate                                             |   $0.007242 |   $0.008172 |
| Sandbox billed cost                                              |          $0 |     Unknown |

Here Code costs more model tokens and estimated model money; small selected outputs offer
little offloading benefit. Median per-pair call reduction is 16.67%, conditional on two
successes. Across all four public attempts there were11 direct/7 Code calls,
4,900/4,978 input tokens and 603/865 output tokens, with $0.014624/$0.016876 estimates.
All-attempt p50 is 2.442/3.021 s and p95 is 2.925/3.502 s. No total model-plus-sandbox billing
advantage is established for either corpus.

## Per-task classification

| Task                  | Direct                                                   | Code Mode                                          |
| --------------------- | -------------------------------------------------------- | -------------------------------------------------- |
| filter-01             | Pass                                                     | Pass                                               |
| filter-02             | Pass                                                     | Pass                                               |
| filter-03             | Pass                                                     | Pass                                               |
| filter-04             | Pass                                                     | Pass                                               |
| filter-05             | Pass                                                     | Pass                                               |
| chain-06              | Wrong maximum on seed 4; reads6,4,5 instead of 6,4,13    | Pass                                               |
| chain-07              | Pass                                                     | Pass                                               |
| chain-08              | Wrong maximum on seed 18; reads8,18,14 instead of 8,18,7 | Pass                                               |
| chain-09              | Pass                                                     | Pass                                               |
| chain-10              | Pass                                                     | Pass                                               |
| fanout-11             | Pass                                                     | Pass: one parent, three reads                      |
| fanout-12             | Pass                                                     | Pass: one parent, three reads                      |
| fanout-13             | Pass                                                     | Pass: one parent, three reads                      |
| fanout-14             | Pass                                                     | Pass: one parent, three reads                      |
| fanout-15             | Pass                                                     | Pass: one parent, three reads                      |
| bfcl-ro-code-search   | Pass                                                     | SyntaxError: TypeScript declarations in JavaScript |
| bfcl-ro-student-stats | Wrong population standard deviation                      | Pass                                               |
| bfcl-ro-city-distance | Pass                                                     | Pass                                               |
| bfcl-ro-log-compare   | Pass                                                     | Pass                                               |

### Confirmed mechanisms and isolation

**Fan-out/interface correction:** all nineteen Code arms requested exactly one parent each;
all 37 captured Code invocations carried the single-call setting and all 51 direct invocations
retained provider parallel behavior. No multi-parent Code response occurred. Thirty-seven
invocations include final-answer calls; nineteen are initial parent-producing responses.
Each original fan-out completed its three required nested reads, returned its selected array
and passed the unchanged exact answer/read grader. This supports the correction as a bundle;
no ablation isolates the provider setting from inline contracts or stochastic variation.

**Public code search:** the captured body uses valid public read names/arguments, but includes
`type Extract = (line: string) => string;` and `const extractFuncName: Extract = ...`.
The guest reports `code_runtime_SyntaxError` before any nested read. Offline Node `--check`
reproduces the syntax rejection; removing only the TypeScript declaration/annotation parses.
The local parser is Node 24; the actual guest is the pinned Node 20.9.0. No generated body
is executed on the host; successful parsing of the corrected body is not runtime correctness
or a corrected paid grade. The original captured answer remains failed.

**Direct chain-06:** it selects `s04-r20` (score 89, next_seed 5), instead of `s04-r44`
(score 93, next_seed 13), then follows that wrong dependency. **Direct chain-08:** it selects
`s18-r45` (score 90, next_seed 14), instead of `s18-r04` (score 100, next_seed 7). Every one
of fifty appearances of captured direct datasets matches the complete 48-record generator,
including notes. The analysis records maximum serialized semantic input; no missing records,
context pruning, timeout, usage uncertainty or truncation was observed. These are output-level
selection errors, not observations of the model's internal attention/reasoning mechanism.

**Public direct statistics:** find returns the accepted basename and cat completes. The
model returns mean 91.666667 and population_stddev 5.334684, versus the independently checked
six-score population deviation 4.853407. This difference exceeds the existing six-decimal
tolerance; it is not rounding. Positive/negative offline grading controls pass. Unlike the
previous adapter defect, the current failure is model computation after successful reads.

`TestInterfaceCapturedDirectReplay` reproduces all fifteen original direct grades through
the real service, PostgreSQL dispatcher and grader with frozen model responses.
`TestInterfaceCapturedPublicFailures` reproduces the parse rejection/minimal syntax removal
and public statistics grading. Exact reviewed responses, call shapes and private capture
hashes are retained. Protocol-stage instrumentation shows 20 execution attempts and 20
destroys, 45 nested calls including the control, and one runtime syntax error whose adapter
transport/bridge labels are downstream symptoms. No malformed nested invocation, missing
outer return, wrong result-container use, extra parent denial, or local filesystem/network
request was observed in this collection. No discovery/schema operation was emitted: contracts
were supplied upfront and all executed nested calls used valid names and arguments.

## Qualification decision and next actions

**Observed task success improved; qualification does not pass.** There are zero original
direct-only losses and two Code-only improvements, but the existing conservative one-sided
95% bound on Code-only failure probability is **18.10%**, not within the proposed five-point
margin. On the public slice there is one direct-only and one Code-only success; its bound
is 75.14%, with only four pairs. Correlated synthetic generation and adapted public prefixes
further limit generalization. These are not ratified noninferiority studies.

The proposed 30% median composition-call reduction is also **not met**: direct fan-out already
bundles its calls, so five of eight matched composition pairs have 0% reduction. Successful
chain savings and original large-payload token/model-cost savings are real observations,
but do not satisfy that median target. No accepted latency/cost tradeoff threshold exists;
matched original Code execution latency rose 53.24%. Actual sandbox bills remain unavailable.

Keep #103/AH4.4 open and production Code Mode disabled. Retain the tested interface correction
and adapter fix. Remaining recommendations are offline JavaScript-generation controls (including
TypeScript rejection), more reliable direct numeric/maximum-selection behavior, and an explicit
decision on statistical and latency/cost criteria. Do not weaken corpus, limits or grading to
make this candidate pass. A supported successor model may be evaluated later because GPT-4.1's
shutdown is scheduled, but stronger-model promotion alone is not a substitute for interface
design and measured qualification. No further paid collection is authorized by this round.

## Verification and handoff

Before collection: `npm run format`, `format:check`, `lint`, `typecheck`, relevant PostgreSQL
agent/AI/sandbox suites and focused offline controls ran. Format/check/typecheck and feature
lint pass; root lint has the single unrelated existing whitespace finding at the owner's
untracked `apps/api/test/baseline_server_test.go:108`. Post-collection offline replay/parsing
tests also pass. No HTTP contract or SQL changed, so generation checks were not required.
Historical raw artifacts, claims, original corpus and original grader retain their hashes.
The durable/HTTP/worker/SQL paths were untouched; coordination is sent with published SHAs.
