# AH4.4 interface-correction collection plan

Date: 2026-12-10. The owner's continuation, read in the durable-work thread, is
"continue with lambda finish and benchmark as needed". The relayed bounded proposal
authorizes targeted offline corrections and **at most one further paired collection**
within the existing **$20 aggregate model cap** and **$10 cumulative E2B ceiling**.
This is a new finite collection, not a retry of the preserved stronger-model claim.
No automatic rerun, production enablement or acceptance-criteria change is authorized.

## Corrections and offline evidence

The [previous results](agent-harness-ah44-stronger-results.md) identify five fan-outs with
three parent calls despite a one-parent policy, and public bodies that guessed tool
names/arguments or used Python/local filesystem code instead of the provided tools.
The public find/cat composition defect was already corrected after that collection.

Two interface changes are frozen for this round:

1. The semantic request can ask for one provider tool call per response. OpenAI maps it
   to `parallel_tool_calls=false`. Agent execution sets it when Code Mode is offered;
   the evaluation decorator preserves parallel direct reads and restricts only the Code
   arm. This is advisory configuration; trusted admission still rejects extra parents.
   No model response is silently deduplicated, merged, retried or converted to success.
2. Code Mode receives the authorized discovery page's read-tool descriptions, input
   schemas and output contracts in its tool description, with single-body, JavaScript
   and trusted-read guidance. It receives no new capabilities, task solution, fixture
   values or answer. Public read metadata now states per-operation argument/result
   shapes. The snapshot does not replace per-call authorization or discovery.

OpenAI's [primary function-calling guide](https://developers.openai.com/api/docs/guides/function-calling)
states that `parallel_tool_calls=false` ensures zero or one tool call. Context7 retrieved
this documentation before implementation. The provider's default was true; the old adapter
omitted the field. A local HTTP regression reproduced that omission (failed on the true
single-call case), then passed after correction. Direct requests omit the setting.

Feature-local controls cover authorized contract visibility, absence of foreign contracts,
schema copying, public find-to-cat composition, captured malformed arguments/syntax,
all fifteen captured original direct outcomes and existing policy/bridge replays. Generated
source is never run on the host; syntax checks are parse-only. These controls establish
configuration and dispatch behavior, not proof that the model will use the interface correctly.

## Frozen task and spending envelope

The [delta manifest](../../apps/api/internal/agent/testdata/interface-model-evaluation-v1.json)
pins the previous manifest hash and previous report hash. Model snapshot remains
`gpt-4.1-2025-04-14`, with $2/M input and $8/M output, and the same adapter/endpoint.
Original fifteen tasks, user prompts, data, grader and limits are unchanged. Four public-derived
tasks and their grader remain separate; they are not an official BFCL score. Candidate/interface
comparison is intentional; this is not an isolated model-only experiment.

Use the existing nineteen-pair alternating-arm runner: maximum 152 non-retried calls,
four invocations per run, 1,024 output tokens, 16,384 reported input tokens, 64 KiB serialized
input, four actual tool executions (one Code parent plus three nested reads), 60-second run,
15-second code execution, and at most 20 attempted VM creates of 30 seconds. The first VM
runs the scripted public code-search control before inference. Failure preserves the claim
and admits no model call. Cleanup must be confirmed after every arm.

The previous collection's report SHA-256 is
`eeaca4acf38a39533a890485042866c1a7facd0fd4ee4fd589900534ecd1c7b8`.
It confirms $0.378714 model upper estimate, zero outstanding liability, 79 calls and 20 VMs.
The new budget starts with that model cost already spent, leaving **$19.621286** under the
same $20 cap. Per-call hold remains **$2.103344**, covering full model context plus output;
only confirmed final usage releases unused liability. Unknown usage or persistence halts
admission. Aggregate report cost includes the prior amount and also records it separately.

Sandbox historical reservation increases from $9 to **$9.0186**, carrying forward all twenty
previous 30-second lifetimes at 31 micro-USD/s. New at most 20 creates reserve another
**$0.0186**, yielding **$9.0372** cumulative reservation. This remains a conservative compute
reservation policy, not verified invoice balance. Actual billing, fee minima and taxes
remain unknown. The durable worker confirms zero real VMs and will allocate none without
coordination. Check the provider's running/paused inventory before the cohort and stop on
uncertain cleanup, new historical exposure, concurrency or changed rates/fees.

Freeze the commit and manifest hash, publish them to #103 and the durable thread, and use
only `LAMBDA_AGENT_INTERFACE_EVAL=1` with `TestCodeInterfaceAgentEvaluation`. Its new
`ah44-interface-public-v1.claim.json` is create-only and independent of candidate hash.
The original claims/reports/capture hashes remain unchanged. Exact requests/responses stay
in a new private directory outside Git; publish sanitized traces and reviewed synthetic
replay responses. No credential, provider continuation or raw usage metadata is retained.

## Analysis and qualification

Publish every arm, including failures/incomplete pairs; classify root causes from source,
stage and tool-argument evidence without treating bridge transport symptoms as root causes.
Compare with both mini pilots and the first stronger candidate. Report successful matched
work calls, tokens, latency and model estimates; sandbox billing stays null unless retrieved.
Separate original and public-derived summaries and disclose the public adapter correction.

Keep proposed 30% median composition-call reduction and at most 5-point success loss unchanged.
These small samples cannot establish the latter margin even with zero observed loss (the
fifteen-pair one-sided zero-loss bound is about 18.1%). Thresholds and latency/cost tradeoffs
remain unratified. Report observed gates and statistical uncertainty separately; a completed
or improved collection alone cannot qualify production Code Mode or close AH4.4.
