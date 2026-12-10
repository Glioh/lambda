# AH4.4 diagnostic evaluation: root causes and remaining qualification

Status: **One authorized diagnostic pilot completed. AH4.4 remains open and Code Mode
remains disabled in production.** This is failure analysis, not milestone qualification.
No stronger model, automatic retry or corrected-candidate paid rerun was performed.

The diagnostic candidate was frozen as `3f51729a474ce865278338b06b006a027448cb3d`.
The [diagnostic plan](agent-harness-ah44-diagnostic-plan.md) records the owner's authorization.
The original model snapshot, corpus, prompts, grader, arm order and execution limits were
preserved. The manifest SHA-256 remains
`984a3c772613d6faa60c860a2fd58a36eb9ec89656250aaafa6ea0d3b2e9476a`.
The bootstrap's error reporting and test-only observation decorators are deliberate differences.

[Raw diagnostic report](raw/ah44-diagnostic-evaluation/20261210T054402Z-fd788ba7-f9c1-4f4b-a898-5fafe9b5adfa.json) ·
[Execution log](raw/ah44-diagnostic-evaluation/paid-diagnostic-pilot.log) ·
[Per-arm classifications and private capture hashes](raw/ah44-diagnostic-evaluation/diagnostic-analysis.json) ·
[Original artifact checksums](raw/ah44-diagnostic-evaluation/original-evidence-sha256.json) ·
[Original pilot](agent-harness-ah44-pilot-results.md).

## Collection and spend

All fifteen pairs completed in **107.805 seconds**, with **57 non-retried model calls**,
final usage accounting on every call, and **15 E2B create / 15 destroy operations**. Every
per-arm cleanup listing was empty; no usage, budget or cleanup stop guard triggered. The
create-only claim remains in the diagnostic raw directory. It must not be removed to retry.

The model estimate is **$0.025984**: $0.023576 direct and $0.002408 Code Mode, using the
original uncached list-price assumptions and per-request upward rounding. Conservative
pre-call reservations totaled **$1.155732**, below the $3 ceiling. These are estimates,
not invoices. Fifteen thirty-second VM lifetimes reserve at most 450 VM-seconds,
**$0.0136125 at the previously recorded E2B list rate**, under the existing total $10
authorization. This is an additional reservation, not measured billing or a new $10 allowance.
Actual E2B charges were not retrieved through the configured adapter; billing stays unknown.

Exact synthetic semantic requests and responses were captured in 57 create-only private
files outside Git. They contain synthetic data and generated code, with credential detection
before persistence. The reviewed replay fixture publishes only synthetic model output,
normalized argument JSON, protocol stimuli, and dataset hashes; it omits scope identities
and provider credentials. The analysis ledger retains hashes of all private capture files.
The original raw artifacts, manifest and prompt-source file match all twelve recorded hashes.

## What failed, and what did not

The diagnostic evidence identifies model-output and interface-use failures. It does **not**
identify a broken sandbox allocation, corrupted dataset or RPC serialization defect.

- **Invalid JavaScript: three cases.** `filter-03` and `chain-10` supplied an unparenthesized
  `async () => {...}()` expression. `fanout-15` omitted a separator between an arrow-function
  assignment and the following `const` on the same line. The guest reported SyntaxError
  before any nested read. Offline parse-only checks reproduce all three failures, and minimal
  parentheses/separator corrections parse successfully. Parsing does not establish runtime
  correctness; `fanout-15` also contains an object/array mistake.
- **Wrong return-container interpretation: two observed TypeErrors.** `filter-04` calls
  `.filter()` on the dataset object; `fanout-13` calls `.reduce()` on that object. The tool
  returns `{user_id, run_id, seed, records:[...]}`. Both completed the first read, then emitted
  a guest TypeError. The private source and full synthetic dataset contract support this
  attribution. The TypeError itself is a guest claim, not a trusted exception stack.
- **Premature outer completion: three confirmed chain traces.** `chain-07/08/09` declare an
  async helper and invoke it without `return` or `await` in the outer body. Their captured
  frame sequences are two reads, a null return, then the third read. The host correctly
  rejects activity after return. The generic `code_bridge_internal` / provider `transport`
  labels are downstream symptoms; the captured sequence and source identify the missing
  outer return. Offline protocol replays reproduce the rejection without executing guest code.
- **`filter-05` has two code defects and one unresolved stream detail.** Its async helper
  uses `dataset.filter()` and is invoked without an outer return. The captured summary shows
  a read, a null return, then a bridge failure. An unhandled rejection reaching stderr is
  consistent with that source, but the stream kind was not retained. Its offline stderr
  stimulus is explicitly a reconstructed hypothesis; it must not be described as the original
  captured bytes. Missing outer return and wrong-container use are visible in the source.
- **Multiple parent executions: all five fan-outs requested three `codemode` calls.**
  `fanout-11/12/14` completed the first body with null and were denied on the second parent
  admission because only one Code Mode execution is allowed per run. Each body also omitted
  its outer return and read only one of the three datasets. `fanout-13/15` failed earlier in
  their first body. This is model misuse of an advertised restriction, not evidence the
  restriction should be relaxed. A valid fan-out uses one body containing three nested reads.

There were **zero discovery/schema operations** in the guest traces: generated bodies directly
invoked the named fixture tool. Discovery implementation failure was not exercised. The top-level
Code Mode argument envelopes were valid; the one observed out-of-schema records argument was
direct `chain-06`'s seed 27. No guest source attempted external network access or an external
write. No sandbox initialization failure, unavailable runtime, timeout, output cap, partial model
stream, context pruning or provider-usage uncertainty was observed. The largest semantic input
was 42,404 bytes, below 64 KiB. Every captured direct context dataset contained all 48 records
and matched the generator, including notes, scores, groups and next seeds. This rules out missing
records in these captured semantic requests; it cannot reveal the model's internal attention.

## Per-task classification

The replay fixture links each arm to its original invocation IDs, exact reviewed source and
model answers. Successful terminal status alone is insufficient: nine direct answers had
successful execution but failed grading.

| Task      | Direct arm                                                                                   | Code Mode arm                                                                                       |
| --------- | -------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------- |
| filter-01 | Pass                                                                                         | Pass                                                                                                |
| filter-02 | Pass                                                                                         | Pass                                                                                                |
| filter-03 | Returned five beta IDs scoring 59–63 despite threshold 70; correct answer is `[]`            | SyntaxError: unparenthesized async arrow                                                            |
| filter-04 | Pass                                                                                         | TypeError: dataset object used as array                                                             |
| filter-05 | Pass                                                                                         | Missing outer return plus dataset object used as array; exact post-return stream subtype unresolved |
| chain-06  | Read seeds 6, 19, then attempted 27; required 6, 4, 13. Seed 27 rejected by schema           | Pass: reads 6, 4, 13 and returns exact IDs                                                          |
| chain-07  | Read 7, 18, 4 instead of 7, 2, 3; wrong maxima and transitions                               | Missing outer return; third invoke after null return                                                |
| chain-08  | Read 8, 4, 20 instead of 8, 18, 7; wrong maxima and transitions                              | Missing outer return; third invoke after null return                                                |
| chain-09  | Read 9, then parallel 17/10, then 19 instead of dependent 9, 12, 1; extra read and wrong IDs | Missing outer return; third invoke after null return                                                |
| chain-10  | Read 10, 19, 20 instead of 10, 5, 2; wrong maximum selection                                 | SyntaxError: unparenthesized async arrow                                                            |
| fanout-11 | Wrong maxima; also returned gamma/beta records despite alpha requirement                     | Second of three parent calls denied; first body omitted return and did only one read                |
| fanout-12 | Alpha records selected, but first two below the per-dataset maxima                           | Second of three parent calls denied; first body omitted return and did only one read                |
| fanout-13 | Pass                                                                                         | TypeError: dataset object used as array; three parent calls also requested                          |
| fanout-14 | Wrong maximum for seed 14 and gamma record for seed 16                                       | Second of three parent calls denied; first body omitted return and did only one read                |
| fanout-15 | Wrong maximum for seed 15 and gamma/beta records for seeds 16/17                             | SyntaxError: missing separator; three identical parent calls also requested                         |

## Why the direct chains fail despite scripted controls

The diagnostic model fails the task computation **before** the grader: four chain answers
select wrong records/next seeds, and `chain-06` eventually invents a seed outside 1–20. For
example, `chain-10` returns `s10-r04` (score 97), whose next seed is 19. The actual maximum is
`s10-r22` (score 100), whose next seed is 5. The model's wrong first maximum sends the chain
down a different branch. `chain-07` returns `s07-r18` (score 94) instead of `s07-r42` (score 98)
and its subsequent read is inconsistent even with the selected record's next seed.

These are confirmed output-level reasoning/selection errors with the correct data available.
Long synthetic notes may contribute to attention or extraction difficulty, but no causal
ablation was authorized or run. The model's internal cognitive mechanism remains unobserved.

All fifteen scripted direct controls pass within the original limits, including three dependent
reads plus final answer in four calls. The independent ground-truth oracle and negative grader
controls pass. The diagnostic `chain-06` Code Mode arm also succeeds on the real sandbox with
two model calls, using the same underlying dataset and grader. The corpus is solvable; the
grader is not simply rejecting all chains. `chain-09` wastes its budget on an extra dependency
branch, but **none of the five diagnostic chains exhausted the invocation limit**.

The original pilot's five chains also returned wrong answers after four calls. Their raw
payloads were not retained, so these new mechanisms are plausible explanations of the original
pattern, not recovered historical facts. The original `fanout-14` budget subtype remains unknown;
the diagnostic wrong answer does not retroactively establish that subtype.

## Offline isolation and targeted correction

`TestEvaluationDiagnosticCapturedReplay` replays all thirty arm outcomes through the actual
service, PostgreSQL dispatcher and grader with frozen model responses and synthetic protocol
stimuli. It also verifies 49 appearances of direct datasets against hashes of the original
complete payloads. This reproduces model errors, policy denials, runtime-error classes and
post-return rejection. It is not a full JavaScript execution replay. `filter-05`'s reconstructed
stderr is marked in the fixture and remains a hypothesis.

`TestEvaluationDiagnosticSyntaxIsolation` uses Node `--check` to parse all fifteen first bodies
without execution. It confirms the three syntax failures and minimal grammar corrections.
The local parser is Node 24; the frozen guest runtime is Node 20.9.0. These ordinary grammar
errors agree with the actual guest SyntaxError reports; the parser test makes no broader
runtime-equivalence claim. No generated source runs on the host and no new VM is created.

One **confirmed reporting defect** was corrected after the pilot: post-return frames and
stderr were both reduced to `code_bridge_internal`. The host now reports
`code_bridge_post_return_activity` or `code_bridge_stderr_after_return` while retaining the
same fail-closed `ErrInvalidRequest` semantics. The new assertions failed on the frozen
candidate ([red evidence](raw/ah44-diagnostic-evaluation/failure-reason-regression-red.log))
and pass after the targeted correction ([offline replay](raw/ah44-diagnostic-evaluation/offline-captured-replay.log)).
The paid report is unchanged and retains its original generic reasons. The new stderr category
does not establish that `filter-05` historically used stderr. No paid evaluation of this
post-pilot correction was performed. No sandbox or RPC execution defect was demonstrated that
would justify relaxing the protocol, return fence, egress policy, corpus or acceptance criteria.

## Comparison with the original pilot

| Measure                 | Original direct | Diagnostic direct | Original Code Mode | Diagnostic Code Mode |
| ----------------------- | --------------: | ----------------: | -----------------: | -------------------: |
| Exact graded successes  |            5/15 |              5/15 |               2/15 |                 3/15 |
| Filtering successes     |             4/5 |               4/5 |                2/5 |                  2/5 |
| Chain successes         |             0/5 |               0/5 |                0/5 |                  1/5 |
| Fan-out successes       |             1/5 |               1/5 |                0/5 |                  0/5 |
| Model calls             |              40 |                39 |                 19 |                   18 |
| Input tokens            |         152,069 |           150,996 |              3,997 |                3,785 |
| Output tokens           |           1,569 |             1,514 |              2,768 |                3,053 |
| Estimated model cost    |       $0.023767 |         $0.023576 |          $0.002271 |            $0.002408 |
| All-attempt latency p50 |         2.490 s |           2.346 s |            4.244 s |              4.128 s |
| All-attempt latency p95 |         3.782 s |           3.829 s |            7.724 s |              7.471 s |

The original jointly successful tasks were `filter-01/04`; the diagnostic jointly successful
tasks are `filter-01/02`. Diagnostic Code Mode additionally succeeds on `chain-06` while its
direct partner fails. Diagnostic direct fan-out success moved from `fanout-12` to `fanout-13`.
The two runs have small, correlated synthetic samples and stochastic generations. The one-case
Code Mode difference is not evidence that instrumentation improved quality or that qualification
gates passed. Both runs have two jointly successful pairs with **zero model-call reduction**.

### Equivalent successful work in the diagnostic pilot

Only `filter-01/02` qualify for this within-pilot comparison. No failed/early-stopped arm is
used to claim a work reduction; `chain-06` is excluded because its direct partner failed.

| Measure, summed over the same two successful tasks |          Direct | Code Mode |
| -------------------------------------------------- | --------------: | --------: |
| Model calls                                        |               4 |         4 |
| Input tokens                                       |           6,286 |       933 |
| Output tokens                                      |             139 |       233 |
| End-to-end latency                                 |         4.368 s |   7.684 s |
| Estimated model cost                               |       $0.001028 | $0.000281 |
| Sandbox billed cost                                | $0 (no sandbox) |   Unknown |
| Total model + sandbox cost                         |       $0.001028 |   Unknown |

The original pair totals are in the [previous follow-up](agent-harness-ah44-failure-follow-up.md).
Its pair set differs, so aggregate matched totals across pilots are not equivalent work.
Measured tokens favor Code Mode on these two filters, with more output tokens and higher latency;
actual total-cost advantage remains unestablished because sandbox billing is unknown. These
two pairs establish nothing about successful fan-out or matched chain efficiency.

## Corrective actions and model recommendation

1. Keep the diagnostic distinction between guest errors, policy denial and transport symptoms.
   Preserve these captured failures as offline regression fixtures; keep raw pilot reports immutable.
2. Prepare a future interface candidate that explicitly shows the dataset's `.records` shape,
   requires a top-level `return`, and demonstrates a single body containing all three reads.
   Clarify that defining/invoking an async helper requires returning/awaiting its promise. The
   current descriptor already says one execution per run; examples may improve compliance.
   These changes were **not applied to this paid candidate**, and their benefit is unmeasured.
3. Do not loosen the three nested-read cap, one-parent limit, dependency requirements or exact
   grader. Scripted controls and a real successful chain show those constraints are feasible.
4. A **more capable coding/reasoning model is warranted for a separately approved comparison**:
   the current snapshot repeatedly emits invalid/incomplete bodies and makes selection errors
   even with full direct-tool data. Resolve/clarify the interface first so a stronger model does
   not merely conceal poor affordances. Freeze any revised candidate and a new explicit budget
   packet; do not reuse this authorization. No particular replacement snapshot is selected here.
5. Obtain actual E2B billing or usage export before making total-cost claims. Continue reporting
   null billing rather than converting the conservative VM reservation into measured cost.

Qualification still needs adequate matched-success coverage, a reviewed corpus and statistical
protocol, ratified success/latency/cost gates, and evidence on the final candidate. This diagnostic
pilot supplies failure mechanisms and regression fixtures, not permission to enable Code Mode.

## Final local validation

Repository formatting, formatting check and typecheck pass. The full relevant PostgreSQL-backed
agent, sandbox, E2B-adapter and OpenAI-adapter test suites pass with live-provider flags unset.
The thirty-arm captured replay and parse-only syntax controls pass. Repository-wide lint reports
only the pre-existing whitespace issue in the unrelated untracked
`apps/api/test/baseline_server_test.go:108`; the agent package lint passes. Provider-key scans
of public evidence/fixtures, original evidence checksums and diagnostic report provenance pass.
Raw diagnostic evidence is excluded from formatting so reports and create-only claims retain
their exact original bytes. No HTTP contract or production SQL query changed.
