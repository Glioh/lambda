# AH4.4 approved model pilot results

Status: **Pilot completed; AH4.4 and AH4 remain open.** The measured behavior does not support milestone closure or a Code Mode benefit claim.

[Offline failure follow-up and instrumentation](agent-harness-ah44-failure-follow-up.md)
records subsequent local controls and the limits of historical replay. No additional paid
run is authorized or recorded by that follow-up.

The owner explicitly approved one fifteen-pair synthetic pilot from commit
`96f65f30e745a98aa30750d1f4c676636ae9fbfe`, with at most 120 non-retried OpenAI
`gpt-4o-mini-2024-07-18` calls and $3 model spend, plus at most fifteen E2B VMs
within the existing $10 total E2B ceiling. No second pilot or revised model is authorized.

[Approved packet](agent-harness-ah44-evaluation-plan.md) ·
[Raw report](raw/ah4-model-evaluation/20261210T051221Z-0c72f4e6-2a35-48d7-b0dd-29ace4debda5.json) ·
[Execution log](raw/ah4-model-evaluation/20261210-paid-pilot.log).
The create-only pilot claim is retained in the same directory.

## Outcome

All fifteen pairs completed in 109.287 seconds without triggering the usage, monetary or
cleanup stop guards. Test PASS means the bounded collection completed; it does not mean
the task-quality gates passed. Every attempted arm is included.

| Measure                                              | Direct tools |    Code Mode |
| ---------------------------------------------------- | -----------: | -----------: |
| Exact graded successes                               | 5/15 (33.3%) | 2/15 (13.3%) |
| Invocation attempts                                  |           40 |           19 |
| Observed input tokens                                |      152,069 |        3,997 |
| Observed output tokens                               |        1,569 |        2,768 |
| Estimated total model cost                           |    $0.023767 |    $0.002271 |
| Estimated model cost per success, including failures |    $0.004754 |    $0.001136 |
| All-attempt latency p50                              |      2.490 s |      4.244 s |
| All-attempt latency p95                              |      3.782 s |      7.724 s |

There were only **two jointly successful pairs**, both filters. Their median model-call
reduction was **0%** (two calls in each arm). No chain or fan-out case succeeded in both arms.
The lower total call count in Code Mode includes early failed runs and is not an efficiency
benefit. Code Mode's observed success was twenty percentage points lower. The one-sided
95% upper bound on Code-only loss was 43.98%; shared synthetic generation also limits any
inference beyond these tasks. Thresholds remain unratified.

| Task class      | Direct successes | Code Mode successes |
| --------------- | ---------------: | ------------------: |
| Filtering       |              4/5 |                 2/5 |
| Dependent chain |              0/5 |                 0/5 |
| Fan-out         |              1/5 |                 0/5 |

## Failure accounting and limits

Direct had nine wrong-answer grades and one budget-exhausted run. Code Mode had thirteen
failed runs. All twenty-three failures remain in the raw report. The runner records generic
terminal categories for failed execution; it does not retain generated code, arguments,
selected answers or detailed terminal failure reasons in this report. Therefore this pilot
cannot attribute the thirteen failures to particular runtime, bridge, policy or model errors.
Provider-request and run IDs in the execution log support correlation but are not a diagnosis.
A follow-up should improve sanitized failure provenance before spending on another evaluation.

All 59 calls had final usage accounting; none was retried. Conservative per-call reservations
totaled **$1.196284**, under the $3 ceiling. Estimated model cost from reported usage was
**$0.026038**, using uncached input list prices and upward rounding per request; this is not
an invoice. At most fifteen thirty-second VMs were possible (450 VM-seconds, roughly $0.014
at the recorded E2B list rate); actual provider billing was not retrieved. E2B cost is separate
from model cost. Cleanup checks did not halt the suite; the claim prevents accidental repeat.

## Next work and milestone status

Keep Code Mode disabled in production and keep #103 open. First add sanitized per-failure
reasons and inspect failed invocation shapes using offline fixtures; preserve this pilot
unchanged. Any prompt, implementation or corpus revision creates a new candidate and needs
separate authorization before another paid run. The successful scripted controls and the low
pilot spend do not establish model quality, the proposed 30% call-reduction / five-point
success gates, or an accepted latency/cost tradeoff.

Only raw evidence, documentation and tracker state changed after this pilot. The approved
implementation's prior format/lint/typecheck/PostgreSQL/race evidence remains linked in the
packet. New evidence/docs received formatting and report arithmetic/provenance checks;
paid execution was performed exactly once.
