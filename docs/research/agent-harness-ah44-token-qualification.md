# AH4.4 Code Mode token savings and qualification

Date: 2026-12-12. **Code Mode qualifies under the owner's success-based criterion, and it
cuts model tokens by 86% (95% CI 84–88%) and model cost by 82% on the original corpus.**
It does not save tokens when tool results are small, and it roughly doubles latency.

Frozen candidate `8e25521c233443cafa0a6c2263f569172e8a7206` (`go-migration`), model
`gpt-4.1-2025-04-14`, manifest
[`token-qualification-v1.json`](../../apps/api/internal/agent/testdata/token-qualification-v1.json)
(SHA-256 `0ed420c735943ae5baf0056ff88aa501e1a06a6d5f6f18ead8ad45075e6e723f`).
[Raw report](raw/ah44-token-qualification/ah44-token-qualification-v1.report.json) ·
[Create-only claim](raw/ah44-token-qualification/ah44-token-qualification-v1.claim.json) ·
[Analysis script](raw/ah44-token-qualification/analyze.py) ·
[Analysis output](raw/ah44-token-qualification/analysis.json).
Exact requests/responses stay in a private directory outside Git.

## Authorization and decision

On 2026-12-12 the owner chose option (a): qualify Code Mode on paired task success and
document the latency/cost tradeoff instead of gating on a 30% median call reduction. The
owner authorized up to **$2** to quantify API token savings versus direct tool calling.

Ratified criteria (recorded in the manifest):

| Criterion             | Rule                                                                              | Gating |
| --------------------- | --------------------------------------------------------------------------------- | ------ |
| Task success          | One-sided exact 95% upper bound on Code-only failures over original pairs ≤ 5 pts | Yes    |
| Model calls           | Reported                                                                          | No     |
| Latency               | Reported; accepted tradeoff                                                       | No     |
| Tokens and model cost | Reported per task class                                                           | No     |

## Design and spending

Four replicate rounds of the unchanged original corpus (5 filters, 5 chains, 5 fan-outs;
60 pairs, arm order alternating and counterbalanced between rounds), then the four
public-derived pairs once. Corpus, prompts, grader and limits are unchanged. One real
public-fixture control ran before inference. Sixty zero-loss pairs give a 4.87% bound;
fifty-nine are the minimum for the five-point margin.

The previous $2.10 per-call hold covered the full 1M-token context window and cannot fit a $2
budget. This round holds **$0.148192** per call: the service caps the serialized request at
64 KiB, which bounds input at 65,536 tokens; 70,000 tokens allows provider overhead, plus
1,024 output tokens. Reported input above 70,000 halts the suite. Model ceiling
**$1.85** plus at most 65 x 30 s sandbox reserve (**$0.06045**) fits the $2 authorization.

| Spending                       |                                    Value |
| ------------------------------ | ---------------------------------------: |
| Model calls (no retries)       |                                      295 |
| Model upper estimate           |                            **$1.475972** |
| VM creates / destroys          | 65 / 65; tagged and global listing empty |
| Sandbox compute reserve        |                                 $0.06045 |
| Total against $2 authorization |                                **$1.54** |

A first launch skipped before fixture setup because `TEST_DATABASE_URL` was unset; it made no
model call or VM and its claim file was removed. Collection took 400 s. Concurrent local
test work by other agents shared PostgreSQL during the run, so latency carries the same
confounder as earlier rounds; token counts are provider-reported and unaffected.

## Qualification result

| Original corpus, 60 pairs     | Direct | Code Mode |
| ----------------------------- | -----: | --------: |
| Successes                     |     52 |    **60** |
| Losses to the other arm       |      8 |     **0** |
| One-sided 95% Code-loss upper |        | **4.87%** |

**Qualified: 0 Code-only losses in 60 pairs, bound 4.87% ≤ 5 points.** Direct failures
repeat the earlier mechanism: chain-06/08 select the wrong maximum from 48-record results
(seven times), and chain-10 once stopped without progress. Every round alone reproduced
the earlier single-round picture (bound 18.1%, 0 Code-only losses each).

## Token savings

Matched pairs where both arms succeeded (52 original; per-class bootstrap 95% CIs over pairs).
Cost uses $2/M uncached input and $8/M output.

| Task class                | Pairs | Direct tokens/task | Code tokens/task | Token reduction (95% CI) |   Model cost reduction | Direct $/1k tasks | Code $/1k tasks |
| ------------------------- | ----: | -----------------: | ---------------: | -----------------------: | ---------------------: | ----------------: | --------------: |
| Filter (1 read)           |    20 |              3,251 |            1,126 |       65.4% (65.1–65.7%) |                  58.0% |             $6.87 |           $2.89 |
| Fan-out (3 reads)         |    20 |             10,179 |            1,323 |       87.0% (86.8–87.2%) |                  82.2% |            $21.10 |           $3.75 |
| Chain (3 dependent reads) |    12 |             17,452 |            1,317 |       92.5% (92.4–92.5%) |                  89.7% |            $35.55 |           $3.65 |
| **All original**          |    52 |          **9,193** |        **1,246** |   **86.5% (84.2–88.2%)** | **82.1% (79.4–84.2%)** |        **$18.96** |       **$3.40** |
| Public (small results)    |     2 |              1,297 |            1,566 |  **−20.8%** (−47 to −2%) |                 −13.9% |             $3.61 |           $4.12 |

Including failed attempts, direct spends **$23.88** and Code Mode **$3.43** per 1,000
successful original tasks (7.0x), because failed direct chains still consume full context.

Mechanism: direct calling sends each tool result back to the model, and every later call
re-sends the growing history. Input tokens grow with result size times remaining calls.
Code Mode keeps results inside the sandbox and returns only the selected answer, so its
input stays near the fixed prompt plus tool contract (~1.1k tokens) regardless of data size.
Code Mode spends **57% more output tokens** (writing the program), which is small in
absolute terms (+55 tokens/task) but makes it lose when tool results are small.

Rule of thumb for Lambda workloads: savings scale with how much tool output the model does
not need to read. Below roughly 1–2k tokens of tool output per task, direct calling is
cheaper; at 3k tokens (one 48-record read) Code Mode already saves 58% of model cost, and
multi-step work over larger results saves 82–90%. At gpt-4.1 list prices, the original mix
saves **$15.56 per 1,000 tasks**. The worst-case sandbox reserve is $0.93 per 1,000 tasks
(30 s at 31 µUSD/s), so net savings hold even if every sandbox ran to its lifetime cap.
Actual E2B invoices were not retrieved.

## Tradeoffs

| Matched original pairs | Direct | Code Mode | Change |
| ---------------------- | -----: | --------: | -----: |
| Model calls per task   |   2.46 |      2.00 |   −19% |
| Median latency         | 1.64 s |    3.67 s |  +124% |
| Aggregate latency      |        |           |   +90% |

Sandbox create/exec/destroy dominates the extra latency. Median call reduction is still 0%
for filters and fan-outs (direct fan-outs already batch reads in parallel); chains save 50%.

## Public-derived slice (not gating)

Direct 3/4, Code 2/4 (one Code-only loss: code search). Both Code failures wrote programs
against data they had not seen: code search assumed an `entries` field on the `ls` result
(`code_bridge_internal`), and student statistics assumed a `Score: N` line format and threw
when nothing matched (`code_runtime_Error`). Direct student statistics again computed the
wrong population standard deviation. The previous round's TypeScript failure did not recur.
This slice is four pairs; its bound (75%) carries no qualification weight.

## Decision and follow-up

- AH4.4 (#103) is complete under the ratified criteria. Code Mode remains behind its
  existing production flag until deployment; enabling it is an operational step.
- Offer Code Mode for multi-step or large-result tool work; keep direct calling for tasks
  with small tool results or where the model must inspect unknown formats before acting.
- Follow-ups: let Code Mode inspect a bounded sample/shape before writing parsers (both
  public failures), offline JavaScript-only generation controls, and re-run this suite on
  GPT-4.1's successor before its shutdown.
