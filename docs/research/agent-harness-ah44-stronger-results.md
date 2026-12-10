# AH4.4 stronger-model diagnostic and public-derived results

Date: 2026-12-10. **The authorized collection is complete; AH4.4 remains open and production
Code Mode remains disabled.** A stronger candidate improved the original corpus substantially,
but did not fix fan-out or qualify Code Mode. No automatic retry or corrected-candidate paid
evaluation was performed.

Frozen candidate: `0f894e6bd4bbd86587877f3bab283651f79b8170`, model
`gpt-4.1-2025-04-14`, manifest SHA-256
`757dec81ff92f56f1f48283142e8139d4ba8c62d8a1fa9e01becc3d0f3ab7063`.
The [plan](agent-harness-ah44-stronger-evaluation-plan.md) records authorization, limits,
historical sandbox reservation and limitations. The original fifteen tasks, prompts, grader
and limits are unchanged. The candidate includes interface and AH5 changes since the mini
pilots; this comparison cannot isolate a causal model-only effect.

[Raw report](raw/ah44-stronger-evaluation/ah44-stronger-public-v1.report.json) ·
[Collection log](raw/ah44-stronger-evaluation/collection.log) ·
[Create-only claim](raw/ah44-stronger-evaluation/ah44-stronger-public-v1.claim.json) ·
[Reviewed synthetic model responses](../../apps/api/internal/agent/testdata/ah44-stronger-replay-v1.json) ·
[Analysis and raw checksums](raw/ah44-stronger-evaluation/analysis.json) ·
[Private capture hashes](raw/ah44-stronger-evaluation/private-capture-sha256.json).
Exact private requests and responses remain outside Git; published replay responses omit
provider credentials, continuation, request identities and account scope. No generated source
was executed on the host. The response fixture contains all 38 arms and 79 invocations.

## Collection and spending

All nineteen pairs completed in **122.06 seconds**, with **79 non-retried model calls**, final
usage on every call, no outstanding model liability, and no budget/cleanup halt. The real
scripted public code-search control passed before inference. Twenty VM creates and twenty
destroys include that control; per-arm tagged cleanup listings were empty. There was no
sandbox initialization failure or timeout. The collection PASS means evidence collection
completed, not task-quality acceptance.

The conservative usage-based model estimate is **$0.378714**, below the $20 cap. Before each
call the runner held $2.103344 for full-context liability, releasing unused liability only
after final usage. The direct original arm cost $0.317458, Code original $0.038006,
public direct $0.011664 and public Code $0.011586. Cached input is priced as uncached;
these are upper estimates at list prices, not an invoice.

Twenty thirty-second VM lifetimes reserve 600 seconds, **$0.0186** at the rounded reservation
rate ($0.01815 at the published compute rate). Including the retained $9 historical reserve
gives **$9.0186** against the cumulative $10 ceiling. That is a compute reservation policy,
not a retrieved bill or independently verified cash balance. Minimum/create fees, taxes and
historical invoice totals remain unverified; actual sandbox billing is **unknown/null**.
No total model-plus-sandbox cost advantage is established.

## Comparison against preserved pilots

| Original fifteen-task corpus                      | Original mini | Diagnostic mini | Stronger candidate |
| ------------------------------------------------- | ------------: | --------------: | -----------------: |
| Direct exact successes                            |          5/15 |            5/15 |              13/15 |
| Code Mode exact successes                         |          2/15 |            3/15 |              10/15 |
| Jointly successful pairs                          |             2 |               2 |                  8 |
| Median call reduction on jointly successful pairs |            0% |              0% |                 0% |
| Model invocation attempts, both arms              |            59 |              57 |                 65 |
| Model cost estimate                               |     $0.026038 |       $0.025984 |          $0.355464 |

The stronger original direct arm passed all five filters, three chains and all five fan-outs;
Code Mode passed all five filters and all five chains, but **zero fan-outs**. Direct failures
fell from ten to two; Code failures fell from thirteen originally (twelve diagnostically)
to five. Every stronger Code fan-out requested three parent executions despite the advertised
single-execution contract. Lower all-attempt Code call counts include these early failures
and cannot be treated as successful-work savings.

The [original pilot](agent-harness-ah44-pilot-results.md) and
[mini diagnostic](agent-harness-ah44-diagnostic-results.md) retain their original evidence.
Their payload limitations still apply: stronger traces do not recover historical root causes.

## Equivalent successful work

Only the eight original pairs that passed in both arms enter this comparison. Five are
filters; the three matched chains are chain-07, chain-09 and chain-10.

| Metric, eight matched pairs      |    Direct | Code Mode |
| -------------------------------- | --------: | --------: |
| Model calls                      |        22 |        16 |
| Input tokens                     |    67,969 |     4,934 |
| Output tokens                    |       631 |     1,040 |
| Combined input/output tokens     |    68,600 |     5,974 |
| Sum of per-arm execution latency |  18.152 s |  29.646 s |
| Estimated model cost             | $0.140986 | $0.018188 |
| Sandbox billed cost              |        $0 |   Unknown |

Code uses 27.3% fewer calls in aggregate, 91.3% fewer combined tokens, and 87.1% less estimated
model cost on this matched set, with **63.3% higher execution latency**. These are observed
totals, not population estimates or total billed cost. Per-pair median call reduction is
0% because the five filters use two calls in each arm. On the three matched composition
chains it is 50% (twelve versus six calls); both chain failures and all fan-outs remain
excluded from that conditional success calculation and included in the overall denominator.

For all fifteen original attempts, direct/Code p50 latency is 2.246/3.636 seconds and p95
3.684/4.483 seconds. All-attempt cost per success, including failed work, is
$0.024420/$0.003801. All-attempt input/output tokens are 152,889/1,460 direct and 7,531/2,868
Code, over forty/twenty-five calls. Failed work makes these totals unsuitable as an
equivalent-work efficiency claim.

## Per-task classification and evidence

All invocation IDs, argument hashes, result hashes, sanitized structures and stage events
are in the raw report; exact reviewed synthetic responses are in the replay fixture.

| Task                  | Direct arm                                                           | Code Mode arm                                                                                 |
| --------------------- | -------------------------------------------------------------------- | --------------------------------------------------------------------------------------------- |
| filter-01             | Pass                                                                 | Pass                                                                                          |
| filter-02             | Pass                                                                 | Pass                                                                                          |
| filter-03             | Pass, correct empty selection                                        | Pass                                                                                          |
| filter-04             | Pass                                                                 | Pass                                                                                          |
| filter-05             | Pass                                                                 | Pass                                                                                          |
| chain-06              | Wrong second maximum and third seed: reads 6,4,11 instead of 6,4,13  | Pass                                                                                          |
| chain-07              | Pass                                                                 | Pass                                                                                          |
| chain-08              | Wrong second maximum and third seed: reads 8,18,14 instead of 8,18,7 | Pass                                                                                          |
| chain-09              | Pass                                                                 | Pass                                                                                          |
| chain-10              | Pass                                                                 | Pass                                                                                          |
| fanout-11             | Pass                                                                 | Three parent calls requested; first body reads one dataset; second denied                     |
| fanout-12             | Pass                                                                 | Three parent calls requested; first body reads one dataset; second denied                     |
| fanout-13             | Pass                                                                 | Three parent calls requested; first body reads one dataset; second denied                     |
| fanout-14             | Pass                                                                 | First body completes all three reads, but two extra parent calls still cause denial           |
| fanout-15             | Pass                                                                 | Three parent calls requested; first body reads one dataset; second denied                     |
| bfcl-ro-code-search   | Pass                                                                 | SyntaxError: Python `def extractFuncName` in JavaScript; invented read arguments also present |
| bfcl-ro-student-stats | Adapter defect: returned find path rejected by cat                   | Invented `public.v1.find`/`public.v1.cat`; first unknown tool rejected                        |
| bfcl-ro-city-distance | Pass                                                                 | Invented entity/filters/fields arguments; first read rejected                                 |
| bfcl-ro-log-compare   | Pass                                                                 | Local filesystem code emits guest Error before any RPC; exact error message unavailable       |

Direct chain-06 selects `s04-r26` (score 90, next 7) instead of `s04-r44` (score 93, next 13),
then reads seed 11, inconsistent even with its chosen record. Chain-08 selects `s18-r45`
(score 90, next 14) instead of `s18-r04` (score 100, next 7). All fifty captured appearances of direct context datasets matched the complete 48-record generator, including notes. Full datasets were present in
the captured semantic context; the largest semantic input was 32,239 bytes, below 64 KiB.
These are confirmed output-level selection/dependency errors, not missing-data proof or
an observation of the model's internal reasoning. Scripted controls and independent corpus
ground truth still pass; the unchanged chains are solvable within four invocations.

Fan-out failures terminate as `tool_admission_budget`. The first execution completed and
returned normally; no missing-return or object-versus-array defect was observed there.
In fanout-14, even a complete first composition cannot authorize extra parent requests.
The policy is enforced as specified; this is model/interface misuse, not evidence to relax
the execution limit. Parent responses are not silently deduplicated or converted to success.

Public Code requests exposed the codemode descriptor, synchronous discovery/schema/invoke
APIs, a single-parent restriction and task instructions, but not the read tool's full schema
inline. **No generated body performed discovery/schema.** Public tools were available via
the authorized catalog, yet the model guessed APIs. This identifies an interface-use failure;
whether a compact upfront schema would prevent it is an untested hypothesis. The original
fan-out prompt also asks for three parallel reads, which may cue three parent calls; the
single-body descriptor explicitly contradicts that use. No prompt ablation was performed.

Public city/student bridge `internal` and provider `transport` labels are downstream symptoms
of invalid tool dispatch, not independent evidence of corrupted RPC serialization. Public
log code attempts `require('fs').promises.readFile` for fixtures that live in the trusted
adapter, and invents diff arguments. The captured guest Error occurs before nested calls.
Its exact message is intentionally absent: file absence, module availability and execution
restrictions cannot be distinguished from that class alone. No external network/write
request, context pruning, output truncation or uncertain model usage was observed.

## Public benchmark validity and confirmed adapter defect

The separate four-pair slice scores **direct 3/4 and Code 0/4**, with no matched successes.
It is an adapted read-only prefix subset of BFCL at the pinned revision, **not an official
BFCL score**. The [research](agent-harness-ah44-public-benchmark-research.md) and machine
fixture document consolidation of turns, replacement tools and stricter answer/read grading.
It does not establish general coding capability or benchmark-wide performance.

The frozen adapter returned `{"paths":["./student_record.txt"]}` from find, while cat
accepted only `student_record.txt`. The direct model used the exact returned path and was
rejected before grading. This is a **confirmed implementation defect in the evaluation
adapter**, not a model mistake; it contaminates that pair's capability interpretation.
The raw score remains 3/4 and is not retrospectively upgraded. Scripted direct controls
missed this because their prewritten cat arguments used the basename.

Post-collection correction: return the accepted basename from find. The regression
`TestPublicBenchmarkFindResultCanBeRead` chains actual find output into actual cat. It failed
on the frozen behavior with `cat rejected the exact find result: invalid agent run request`
and passes after the one-line correction, preserving dataset contents, grading and limits.
No paid evaluation of this corrected candidate occurred.

Offline `TestStrongerCapturedDirectReplay` reproduces all fifteen original direct grades
through the service, database dispatcher and grader using frozen model responses.
`TestStrongerCapturedSyntaxAndArguments` parses all submitted Code bodies with Node
`--check` only, confirms the public search syntax error, preserves every three-parent
fan-out response, and rejects captured malformed public arguments. These tests are not
full JavaScript runtime replay. Existing bridge/policy regression tests cover stage
classification and admission; no new VM/model call is used by offline tests.

## Qualification and corrective actions

Observed original Code success remains twenty percentage points below direct, with five
direct-only and two Code-only successes. The one-sided 95% upper bound on Code-only loss
is **57.74%** under the existing conservative loss statistic; this does not prove a five-point
noninferiority margin. The overall matched median call reduction remains 0%, below the
proposed 30% target. Three successful chains show a useful conditional 50% reduction, but
that cannot erase failed compositions. Thresholds and latency/cost tradeoffs remain
unratified. Small correlated synthetic samples and four adapted public tasks limit inference.

Recommended next work, without another paid collection under this authorization:

1. Retain the find-to-cat regression and correct adapter result composition. Treat returned
   identifiers as inputs in future controls, instead of hardcoding their normalized form.
2. Test schema acquisition and single-body composition offline. Consider a compact upfront
   contract or explicit schema-acquisition recipe, and stronger single-parent guidance;
   freeze any prompt/interface change as a separate candidate. Keep the corpus and limits.
3. Distinguish invalid nested tool/arguments from generic bridge-internal symptoms with
   safe stable failure classes; preserve the original recorded labels and avoid error text.
4. Revisit whether model configuration can suppress parallel parent calls, while preserving
   direct fan-out and provider compatibility. Do not silently discard extra requested work.
5. Ratify statistical and latency/cost gates and obtain actual sandbox billing before making
   qualification or measured total-cost claims. Any corrected-candidate paid rerun requires
   a separately recorded bounded authorization.

A more capable model is warranted as an evaluation candidate: the original direct score
rose to 13/15 and Code chains to 5/5. **Promotion alone is insufficient.** GPT-4.1 still
misuses interfaces, and its snapshot has a scheduled shutdown noted in the research.
Choose a supported successor for a future frozen evaluation after interface controls;
this work changes no production model or Code Mode enablement.

## Verification

Relevant agent, AI adapter and sandbox suites run against real PostgreSQL with live opt-ins
absent after collection. Formatting, format check, lint and typecheck are recorded beside
the collection. Root lint has one unrelated existing whitespace finding in the owner's
untracked `apps/api/test/baseline_server_test.go:108`; feature-scope lint passes. No HTTP
contract or SQL query changed, so API/database generation checks were not required.
Original evidence hashes are reverified; the original corpus/grader/reports remain unchanged.
