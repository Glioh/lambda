# AH4.4 authorized diagnostic pilot

Status: owner authorized one additional fifteen-pair diagnostic pilot on 2026-12-10.
The objective is root-cause analysis, not qualification, production activation or milestone
closure. No stronger model or second diagnostic pilot is authorized.

Freeze the instrumented candidate in Git and record its full commit in the create-only claim
and report. Keep `model-evaluation-v1.json` byte-identical (SHA-256
`984a3c772613d6faa60c860a2fd58a36eb9ec89656250aaafa6ea0d3b2e9476a`), along with
the original corpus, prompts, grader, alternating arm order, GPT-4o-mini snapshot
`gpt-4o-mini-2024-07-18`, endpoint, four-invocation run envelope and synthetic fixture data.
The original [pilot packet](agent-harness-ah44-evaluation-plan.md) defines those limits.

The new instrumentation changes failure provenance, not successful computation. The bootstrap
reports bounded guest error classes; the host retains input/sandbox/bridge/runtime/cleanup/
publication stages. Public reports contain call shapes, valid synthetic seeds and IDs, code
structure, context/output byte counts, bridge operation summaries and sandbox operation timing.
Exact synthetic semantic requests/model outputs go into a new create-only private directory
outside Git for static diagnosis; they are not executed on the host. Credential canaries and
create-only checks must pass before paid calls. Public artifacts require review.

Hard limits: 120 non-retried model calls, $3 model spend, no more than fifteen E2B allocations
with thirty-second lifetimes, inside the existing $10 total E2B ceiling. At the recorded
list rate the additional maximum is 450 VM-seconds, about $0.014; billing remains distinct
from that reservation. The provider decorator independently caps create attempts at fifteen.
Unknown usage, provider/execution uncertainty, failed evidence capture or unconfirmed cleanup
stops the suite. No automatic retries, replacement cases or corrected-candidate paid reruns.
New reports/claims go to `raw/ah44-diagnostic-evaluation/`; original pilot artifacts are unchanged.

Before spending, run offline trace/private-capture/redaction/VM-cap tests, corpus ground truth,
negative grader controls, all fifteen scripted direct controls, and bridge/sandbox failure
replays. Run repository formatting, formatting check, lint, typecheck and relevant tests.
Record any unrelated workspace validation failure separately.

For each failed task distinguish malformed generation, interface/discovery confusion, execution
policy denial, sandbox or bridge failure, runtime symptom, incorrect selection/aggregation,
result/context limits, and grader/budget behavior. Static captured source is supporting evidence,
not proof it executed as intended. Reproduce suspected mechanisms through deterministic offline
fixtures and record confirmed defects separately from hypotheses and guest claims. A stronger
model recommendation must account for harness defects first. Keep AH4.4 open and Code Mode off.
