# AH4.4 model evaluation: prepared pilot and approval packet

- Status: **Approved pilot completed on 2026-12-10 UTC.** See [results and remaining gates](agent-harness-ah44-pilot-results.md). The original approval envelope below is preserved.
- Issue: [AH4.4 #103](https://github.com/Glioh/lambda/issues/103).
- Prior executor evidence: [AH4 implementation](agent-harness-ah4-code-mode.md).
- Frozen machine-readable plan: [model-evaluation-v1.json](../../apps/api/internal/agent/testdata/model-evaluation-v1.json).

## Concrete pilot

Run **one** paired pilot using **`gpt-4o-mini-2024-07-18`** at **`https://api.openai.com/v1`**,
with a **$3 model-spend ceiling** and at most **120 non-retried invocation attempts**. E2B
continues under the separately approved remaining $10 total ceiling; this pilot can create
at most fifteen thirty-second VMs (450 VM-seconds, about $0.014 at the recorded list rate).
No alternate model, provider, arbitrary endpoint or automatic rerun is selected on failure.

The fifteen versioned cases comprise five large-payload filters, five three-read dependent
chains and five bounded fan-outs. Each pair uses the same model snapshot, data, ground truth,
run budgets and collection window, with alternating arm order and fresh User/run/VM state.
Arm prompts differ only to specify the available direct/Code Mode interface. The direct arm
receives only the records tool; the Code Mode arm receives only `codemode` and can discover or
invoke the same underlying records tool. This compares forced execution modes, not a router
choosing when Code Mode is beneficial. Latency includes execution, persistence, publication and
Code Mode VM teardown, and excludes identical fixture setup performed before each arm.

The pilot's synthetic variants share a generator and are correlated; they are not fifteen
independent production tasks. No production rollout or milestone closure follows automatically.

## Meaningful large-payload contract

`fixture.v1.records({seed:1..20})` returns a deterministic dataset of forty-eight records with
`id`, `group`, `score`, `next_seed` and substantive synthetic notes. The full response is larger
than 8 KiB and bounded to 14 KiB, including the canonical synthetic User/run binding. It fits
the existing 16 KiB Code Mode bridge frame. No whitespace padding, private documents, existing
Chat history, live connector data or reusable credentials enter the fixture.

Filtering selects qualifying IDs from actual records. Chaining selects the highest-scoring
record and follows its `next_seed` for exactly three reads. Fan-out selects the best alpha-group
record from three distinct datasets. Ground truth is computed by a deterministic grader; both
exact JSON-array answers and the exact multiset of completed read argument digests must match.
A guessed correct answer without the required reads fails. The corpus includes an empty filter
result, dependent seeds and differing selection/order requirements.

`SetEvaluationTools(true)` enables this dataset and `evaluation-v1` only in the internal
evaluation harness. Production calls neither this setter nor `SetCodeSandbox`.

| Resource            | Evaluation-only bound                                                       |
| ------------------- | --------------------------------------------------------------------------- |
| Model invocations   | Four per run; ordinary `mock-v1` keeps two                                  |
| Input               | 16,384 provider-reported tokens and 64 KiB serialized semantic request      |
| Output              | 1,024 provider tokens and 8 KiB semantic text/call bytes                    |
| Tool executions     | Existing four per run; Code Mode parent plus at most three nested reads     |
| Run lifetime        | Existing sixty seconds; Code Mode execution remains at most fifteen seconds |
| Event/result volume | Existing 128 KiB aggregate events and 32 KiB per tool result                |

Migration 00019 permits up to four persisted steps. Application validation still rejects step
three for ordinary mocks, and the evaluation configuration cannot start unless its internal
flag is enabled. Rolling migration 00019 back requires first removing evaluation runs with steps three/four; the down migration refuses incompatible retained rows rather than deleting data. This avoids penalizing the direct arm with the ordinary two-invocation cap
before a three-read chain can produce its final answer. It does not increase ordinary budgets.

## Real semantic transport and billing guard

The existing OpenAI adapter now implements `ai.InvocationModel` using its pinned SDK options
and the existing bounded SSE decoder. Semantic requests are independently bounded to 256 KiB,
responses to 8 MiB and wall time to the caller's deadline or sixty seconds. No SDK retries or
HTTP redirects; unsupported continuation, invalid history, ambiguous aliases and unknown tools
fail closed. Incomplete streams never release tool calls. Normal text-stream consumers retain
their existing path. Merely adding this interface enables no public agent route or paid use.

Lambda tool names contain dots, which OpenAI function names do not allow. The adapter uses
stable SHA-256 aliases for incompatible names, checks catalog collisions before I/O, preserves
historical call/result IDs and maps only names present in the exact request catalog back to
Lambda names. The trusted dispatcher remains authoritative for every effect.

Provider keys stay in the trusted host. Only generated task prompts, synthetic data/IDs and
tool metadata are sent to OpenAI; no existing User data or account credentials are disclosed
to the model or sandbox. Local HTTP fixtures prove wire history/usage, alias mapping, no retries,
no redirected credential forwarding, cancellation and error-body redaction.

The [official model page](https://developers.openai.com/api/docs/models/gpt-4o-mini) and
[pricing page](https://developers.openai.com/api/docs/pricing), checked through Context7 during
preparation, specify $0.15/M input and $0.60/M output tokens and a 128,000-token context window.
The pilot reserves **20,276 micro-USD before each call**, conservatively using 131,072 input
tokens plus 1,024 output tokens at those prices, rounded upward. All 120 maximum attempts
reserve $2.43312, below the proposed $3 ceiling. Reservations are never refunded on uncertainty.
Reported costs use uncached input prices conservatively; they are estimates, not invoices.

Unknown/partial usage, provider failure, unexpected usage limits, source mismatch, unconfirmed
execution/cleanup or an exhausted budget stops the suite. Failures remain in the report;
there is no best-of-N selection. An atomic create-only pilot claim prevents simultaneous or
accidental repeated execution of the same approved commit/manifest. A stopped claim stays in
place until the owner reviews it; the agent never deletes it to retry automatically.

## Analysis and gates

The report records the exact commit/manifest, prompt and request hashes, task/arm/run IDs,
terminal outcomes, failure causes, invocation attempts, observed token counters and certainty,
cost estimates, and latency distributions. It includes all attempted failures and reports any
incomplete pair. Per-success cost includes failed-attempt costs; unknown cost remains null.

Model-call reduction is measured only on paired successes with its denominator reported.
Success degradation uses a one-sided exact binomial upper bound on Code Mode-only failures;
ignoring reverse improvements is conservative for absolute degradation. Even with zero such
failures, fifteen pairs have an upper bound around **18.1%**, so this pilot cannot establish a
five-percentage-point noninferiority gate. Synthetic task correlation further limits inference.

The PRD's 30% median call-reduction and five-point success targets remain proposals, and no
latency/cost regression threshold has been accepted. The report explicitly records
`thresholds_ratified:false`. Review the actual pilot results before approving a larger corpus,
statistical claim, deployment tradeoff or AH4 closure. This packet requests a measurement pilot,
not approval to relax the gates or turn Code Mode on for Users.

## Preparation validation

The final-source scripted controls passed fifteen direct cases and fifteen real E2B cases
on 2026-12-10 UTC. Every E2B case confirmed an empty provider listing after cleanup; the
suite took 53.101 seconds. These are executor/grader controls, with **zero paid model calls**.
The manifest SHA-256 is
`984a3c772613d6faa60c860a2fd58a36eb9ec89656250aaafa6ea0d3b2e9476a`.

[Source hashes and configuration](raw/ah4-model-evaluation/20261210-controls-provenance.json),
[direct control log](raw/ah4-model-evaluation/20261210-direct-controls.log) and
[actual E2B log](raw/ah4-model-evaluation/20261210-e2b-controls.log) preserve the evidence.
Validation uses a clean HEAD archive overlaid with the scoped source changes, excluding
unrelated local load-test work and its untracked baseline test.

Repository format, format check, lint, type check and SQL generation drift checks pass.
The full serial Go/PostgreSQL run passed every package except a ten-second test-database
teardown timeout after the database property test's assertions passed. That package passed
an isolated rerun; both the [initial full log](raw/ah4-model-evaluation/20261210-backend-first.log)
and [isolated recheck](raw/ah4-model-evaluation/20261210-database-recheck.log) are retained.
The [initial Linux race run](raw/ah4-model-evaluation/20261210-race-first.log) hit the same
fixture teardown timeout. The [serial race recheck](raw/ah4-model-evaluation/20261210-race-recheck.log)
passed both agent and OpenAI packages (70.732 s / 1.187 s) without a race report.
HTTP contracts did not change.

## Operator command, only after approval

The operator must set the approved commit and the SHA-256 of the committed manifest, rather
than accepting whatever happens to be in the checkout. The runner rejects dirty relevant API
sources. Configured OpenAI and E2B keys are read through existing local secret files and never
placed in the command text. From `apps/api`:

```powershell
$env:LAMBDA_AGENT_MODEL_EVAL='1'
$env:LAMBDA_AGENT_EVAL_COMMIT='<owner-approved full commit>'
$env:LAMBDA_AGENT_EVAL_MANIFEST_SHA256='<owner-approved manifest digest>'
$env:TEST_DATABASE_URL='postgres://lambda:lambda@127.0.0.1:55433/lambda?sslmode=disable'
node --env-file=../../.env --env-file=.env -e "process.exit(require('node:child_process').spawnSync('go',['test','-count=1','-v','-timeout=40m','-run','^TestAgentModelEvaluation$','./internal/agent'],{stdio:'inherit'}).status??1)"
```

The separate `LAMBDA_E2B_CODE_SMOKE=1` flag only runs authorized executor controls with a
scripted model. It cannot opt into this paid pilot. Reports/claims are create-only files under
`docs/research/raw/ah4-model-evaluation/`; no existing report is overwritten.
