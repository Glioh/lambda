# AH4.4 failure follow-up

Status: local instrumentation and offline controls; no new paid evaluation. Code Mode stays
disabled in production and AH4.4 remains open. The original manifest, report, claim and logs
are unchanged. These implementation changes constitute a new candidate and carry no authority
to rerun the pilot.

## What the original evidence can establish

The [pilot](agent-harness-ah44-pilot-results.md) had ten direct-arm failures: nine
`wrong_answer` grades and one `budget_exhausted` run (`fanout-14`). All five chain runs
reached a successful terminal answer after four calls but failed the exact answer grader.
The other wrong answers were `filter-03`, `fanout-11`, `fanout-13` and `fanout-15`.
The grader checks the answer before checking completed reads, so `wrong_answer` does not
establish that the required reads were correct or complete. The budget failure's precise
resource is absent from the report. Do not attribute it to the model-call cap without evidence.

The run fixture uses an isolated temporary PostgreSQL database and removes it after testing.
The original report retained hashes rather than generated code, arguments, selected answers
or terminal reasons. Exact replay of those failures is therefore unavailable. Neither a
reconstructed fixture nor a successful scripted run is evidence of what the original model did.

## Corpus validation and offline isolation

`TestEvaluationDirectControls` passes all fifteen tasks through the real service, dispatcher,
PostgreSQL records and grader, within the existing four-call envelope. This includes three
dependent reads plus a final answer for each chain. The pre-pilot real E2B controls are linked
in the [approved packet](agent-harness-ah44-evaluation-plan.md); they were not repeated here.

`TestEvaluationCorpusGroundTruth` compares all fifteen cases against a frozen independent
sort-based oracle. Its Python calculation enumerated each record using the published score,
group and next-seed formula, sorted by descending score then ascending ID, and followed three
seed transitions for chains. It did not call `bestFixture`, `expectedEvaluation` or the Go
grader. `TestEvaluationGraderNegativeControls` rejects a wrong answer and a correct answer
without the required reads. These controls establish synthetic solvability and basic grader
discrimination; they do not establish representativeness or explain model mistakes.

`TestEvaluationOfflineFailureReplay` injects sandbox refusal, invalid bridge frames,
guest-reported TypeError/SyntaxError and a successful return through the actual host bridge
and dispatcher with an in-memory sandbox provider. It verifies failure provenance survives
adapter error reduction and reaches the terminal record. These are controlled protocol
replays, not execution of historical model code or a substitute for real sandbox validation.
Generated source never executes in a host JavaScript process.

From `apps/api`, with the local test database running:

```powershell
$env:TEST_DATABASE_URL='postgres://lambda:lambda@localhost:55433/lambda?sslmode=disable'
go test -count=1 -v -run '^TestEvaluation' ./internal/agent
```

## New failure evidence

The test runner records each model invocation/attempt ID, stop category, provider/usage
failure class, call count/order, allowlisted tool identity, argument size/hash and envelope
shape. Valid synthetic seeds and selected fixture IDs are retained. Unknown tool names,
argument fields and arbitrary answer text are not retained.

Generated code is recorded as **structure only**: a fixed JavaScript/fixture vocabulary and
punctuation survive; comments, literal bodies, arbitrary identifiers, numbers and non-ASCII
characters are masked. The argument digest identifies the original payload. This deliberately
lossy view helps inspect invocation mistakes but cannot reproduce code semantics. Review it
before publication; redaction is not a license to feed private data into this synthetic suite.

The runner also records sandbox create/exec/destroy durations, execution outcome/exit code,
nested invocation shapes and bridge failures. It never retains commands, capabilities,
stdout/stderr, provider response bodies, error messages or stacks. Terminal failures distinguish
input, sandbox, bridge, runtime, cleanup and publication stages. The bootstrap now reports an
allowlisted error class for both synchronous compilation and asynchronous execution failures.
Guest-reported error classes are untrusted diagnostic claims; they grant no authority.

Use these seams to distinguish hypotheses in a separately authorized run: malformed calls
before dispatch implicate model/interface behavior; bridge denials identify protocol/policy
failures; allocation/provider errors identify sandbox failures; guest exceptions identify a
runtime symptom; successful execution with an incorrect selected answer identifies task
behavior. A symptom alone does not establish the underlying cause.

## Equivalent successful work

The original report contains only two jointly successful pairs: `filter-01` and `filter-04`.
The following totals use exactly those tasks in each arm, once each, without including early
failed runs as efficiency gains. Source: the immutable pilot raw report.

| Measure                    |          Direct | Code Mode |
| -------------------------- | --------------: | --------: |
| Successful matched tasks   |               2 |         2 |
| Model calls                |               4 |         4 |
| Observed input tokens      |           6,291 |       936 |
| Observed output tokens     |             139 |       236 |
| Estimated model cost       |       $0.001029 | $0.000284 |
| Total end-to-end latency   |         5.117 s |   8.683 s |
| Sandbox billed cost        | $0 (no sandbox) |   Unknown |
| Total model + sandbox cost |       $0.001029 |   Unknown |

These two filtering tasks support no chain/fan-out efficiency claim. Model estimates use the
original uncached list-price assumptions and are not invoices. No per-task sandbox lifetime
or billing was retained, so the original maximum 450 VM-seconds cannot be allocated to these
two tasks as actual cost. New summaries include `equivalent_successful_work` with matched
calls, observed tokens, latency, model estimates and nullable sandbox billing; the all-attempt
failure accounting remains present. Sandbox lifecycle durations aid diagnosis but are not billed
VM lifetime. Unknown billing stays null, so a total-cost advantage remains unestablished.

## More capable model: pending separate approval

No model selection, provider call or additional E2B allocation was performed. Before a new
evaluation, freeze a new candidate commit and manifest with the exact model snapshot, endpoint,
price assumptions, input/output and call limits, total model budget, VM count/lifetime/cost
ceiling, corpus/prompts, redaction rules and analysis. Review the offline controls first and
obtain explicit approval for that concrete packet. The current runner remains pinned to the
original model and budgets; changing an environment variable cannot authorize a different one.
Thresholds, rollout and milestone closure remain unratified.
