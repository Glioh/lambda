# AH4.4 stronger-model and public-derived evaluation plan

Date: 2026-12-10. Authorization: the repository owner approved standing application of
future policies, including paid policies, and the latest coordination instruction requests
this AH4.4 slice with a **hard $20 aggregate model cap** within the **existing cumulative
$10 E2B ceiling**. This authorizes one bounded collection, not automatic retries or a
production Code Mode release. Coordination is recorded in #103 and the durable-work thread.

## Frozen comparison

Use `gpt-4.1-2025-04-14` on the existing OpenAI Chat Completions adapter. The account's
read-only model lookup returned HTTP 200 on 2026-12-10; no inference request was used for
that check. Official model/pricing sources and deprecation limits are recorded in the
[primary-source research](agent-harness-ah44-public-benchmark-research.md). This is a
stronger coding/tool model than the original mini candidate, not proof of a fix. It is a
non-reasoning model and remains within the original 1,024-completion-token limit; no hidden
reasoning allowance or provider change is introduced.

The [machine manifest](../../apps/api/internal/agent/testdata/stronger-model-evaluation-v1.json)
pins the model, rates, endpoint, 152-call maximum, $20 cap, twenty attempted VM creates and
thirty-second provider lifetimes. Freeze the candidate commit and manifest hash before
collection. The suite has one create-only claim independent of commit/hash; changing the
candidate cannot silently obtain another run under this authorization. Retain any failed
claim and report rather than deleting it to try again.

Run the original fifteen synthetic pairs unchanged: same corpus SHA-256
`984a3c772613d6faa60c860a2fd58a36eb9ec89656250aaafa6ea0d3b2e9476a`, prompts, data, four model
invocations/run, 16,384 reported input tokens, 64 KiB serialized context, 1,024 output tokens,
four actual tool executions (Code Mode parent plus three nested reads), sixty-second run
and fifteen-second execution limits, exact answer/read grading and alternating arm order.
The candidate includes the already published interface clarification and AH5 changes;
historical comparisons are therefore candidate/model comparisons, not an isolated causal
estimate of model choice alone. Do not alter historical claims, reports or graders.

Preparation adds an explicit even-sized paired-success median regression fixture: 0% and
50% reductions must summarize to 25%. The existing summary already averages both middle
values; no summary algorithm or historical report is changed.

## Public-derived slice

Separately run four paired read-only prefixes adapted from BFCL at Gorilla revision
`6ea57973c7a6097fd7c5915698c54c17c5b1b6c8`: `multi_turn_base_33`, `_47`, `_57`, `_8`.
The [extracted public source](../../apps/api/internal/agent/testdata/public-read-benchmark-v1.json)
records retained user turns, exact immutable filesystem strings, source hashes and city
lookup facts. The upstream Apache-2.0 license is retained as
`apps/api/internal/agent/testdata/BFCL-LICENSE`. Unused authentication state and write turns
are omitted, not exposed as available tools.

The adaptation combines the retained turns into one task, replaces upstream classes with
one narrowly tagged `public.v1.read` fixture tool, and requires a final JSON answer as well
as the exact underlying reads. It is **not an official BFCL run or leaderboard score**.
It tests small file/search/statistics/distance compositions, not general coding or large
payload performance. Both arms see identical fixtures and semantics. `diff` counts as one
tool operation, as in the source API, though it reads two immutable strings internally.
The public contract and configuration are internal opt-ins; no host filesystem, network,
connector credentials, writes or production routing are added.

The grader preserves complete one-line source strings and trailing spaces. Population
statistics use divisor N and a six-decimal tolerance of 0.0000005. Required read order is
checked, except the two independent zipcode lookups may swap; the distance call must follow
both. Its symmetric arguments are accepted. Public graders and retained prompts remain
separate from the original synthetic corpus.

## Spend guard and sandbox reservations

Model reference prices are $2/M input and $8/M output; reported cached input is conservatively
priced as uncached for comparable upper estimates. Before each paid call, hold **2,103,344
micro-USD**, covering the full 1,047,576-token model context plus 1,024 output tokens.
One call runs at a time. Reuse the unused hold only after complete final usage bounds its
cost; any partial/unknown usage, transport failure, evidence failure or over-limit report
halts the entire collection with outstanding liability retained. Actual invoice costs are
unknown. No retry occurs inside the SDK or runner. The sum of confirmed conservative cost
and the next call's worst-case hold must fit $20 before I/O.

The E2B published profile rate is $0.00003025/s for 2 vCPU and 512 MiB. Reserve at the rounded
**31 micro-USD/s**, before attempted create, for the full provider lifetime. Twenty creates
including the one pre-inference real-runtime control reserve **18,600 micro-USD ($0.0186)**.
No pause, snapshots, plan change, alternate account or MPP/payment route is used. Empty
running/paused provider listings were confirmed read-only at 2026-12-10T10:43:35Z and
10:45:03Z. Cleanup after every arm must be confirmed by a tagged empty listing.

Historical reconciliation uses full timeout liability, not the small observed-cost estimates:

| Retained cohort                  | Conservative running-time reservation                                 |
| -------------------------------- | --------------------------------------------------------------------- |
| Original spike SDK ledger        | 47 creates, summed timeouts 5,520 s                                   |
| Six additional Go probes         | At most 6 × 120 s = 720 s; every retained probe records kill HTTP 204 |
| AH3 retained isolation cohort    | At most 2 × 300 s = 600 s                                             |
| AH4 final runtime/control cohort | At most 29 × 30 s = 870 s                                             |
| AH4.4 preparation controls       | At most 15 × 30 s = 450 s                                             |
| Original model pilot             | At most 15 × 30 s = 450 s                                             |
| Diagnostic model pilot           | At most 15 × 30 s = 450 s                                             |

Those named retained cohorts total at most 9,060 s / **$0.28086** at the rounded rate. Earlier
development probes/repetitions are not a complete invoice ledger, so this run does **not**
claim that $9.71914 is available. Instead reserve **$9 of the existing $10 for historical
exposure**, including those cohorts and substantial headroom for earlier bounded probes;
leave that reservation untouched by observed timing/credits. Add the new $0.0186 reservation
to reach **$9.0186**, below the original ceiling. Other workers are asked not to allocate
E2B VMs during the collection. Any newly identified historical liability beyond the reserved
amount, active/paused uncertainty, fee/rate change or concurrent allocation stops admission.

This is a conservative compute reservation policy, **not a retrieved bill or verified cash
balance**. No separate minimum/create fee was published in the sources checked; paused-storage,
tax and actual plan/invoice totals are unverified. All sandbox billed-cost fields remain null.
Do not make a measured total-cost advantage claim from these estimates.

## Verification and analysis

Before paid inference, run offline meter/exhaustion/unknown-usage, privacy-capture canary,
original-corpus controls and public contract/grading tests against real PostgreSQL. The
public read fixture fails closed on unknown operations, extra/duplicate arguments and
unapproved paths/cities. The suite's first VM runs a scripted public code-search task through
the actual Lambda bridge, validates its selected answer and required reads, destroys the VM
and confirms empty tagged listings. It consumes the same twenty-create allowance. A failed
control preserves the claim and admits no model call.

For every attempted arm retain source/prompt/request/argument hashes, stable run/attempt IDs,
sanitized generated-code structure, tool invocation shape/operation, execution/failure
stage, model usage/certainty and latency. Exact synthetic/public model responses stay in a
new private capture directory outside the repository; credentials and continuation are
excluded. No generated source runs on the host. Equivalent-success aggregates include
model calls, input/output tokens, latency and estimated model cost; actual sandbox billing
remains null. Include all failures and incomplete pairs, with denominators.

Qualification is evidence-led: report the proposed 30% call-reduction and five-point success
targets without weakening them. Fifteen correlated original pairs and four adapted public
pairs cannot establish a five-point noninferiority margin; a zero-loss fifteen-pair exact
upper bound is still about 18.1%. No latency/cost tradeoff threshold has been ratified.
Completing collection does not automatically close #103/AH4 or enable production Code Mode.
