# AH5 implementation and operating packet

Date: 2026-12-10. Scope: bounded, request-owned agent MVP development, including the
approved financial core. Public availability is still an allowlisted **$0 deterministic
preview**. Paid product activation, production Code Mode and durable execution are not
claimed by this release.

The owner directed AH5 development to proceed despite AH4.4 qualification remaining open,
then explicitly accepted the [paid policy](agent-harness-ah52-paid-policy-proposal.md) and
granted standing authorization for future policy decisions, including paid policies. No
additional model evaluation, paid model request, real connector call or VM allocation was
performed for this implementation. A stronger model remains a future evaluation direction.
Paid activation integrations are tracked in [#122](https://github.com/Glioh/lambda/issues/122).
This is a configuration/integration follow-up, not another policy-permission gate.

## Delivered behavior

- AH5.1: [bounded context and private continuation](agent-harness-ah51-context.md).
  Instructions and complete protocol groups remain; authorized artifact references replace
  older large results. Unsupported hosted continuation fails explicitly.
- AH5.2: `usage` owns a separate micro-USD balance, verified-payment deduplication, frozen
  rate cards, run holds, stable operation-liability admissions and one final debit per run.
  UTC daily/monthly limits include outstanding holds across boundaries. Supplier exposure
  includes uncertainty even after a User waiver. Exact integer arithmetic prices cached
  input once, applies the 25% markup to combined costs and rounds once per run. The stored
  rate card and settlement quantities permit independent recomputation.
- Unknown/partial usage remains pending, distinct from explicit zero. Confirmed platform
  faults waive the run. Unresolved holds are fully waived after the bounded reconciliation
  deadline, conservatively avoiding a debit when fault attribution is unavailable. A
  process-owned minute sweep performs reconciliation after restarts; it does not recover
  agent execution. Financial records survive Chat deletion and contain no prompt/results.
- Retained invocation usage includes separate presence flags, optional cache counts and
  bounded private provider usage. OpenAI cached input is a subset of total input; missing
  cache counts remain absent. Unsupported cache splits remain unknown. Model, tool,
  sandbox and storage cost quantities preserve unknown independently of the User's $0
  preview charge. Observed sandbox lifetime is operational time, not a supplier invoice.
- AH5.3: generated capabilities, summary, operations and artifact-download APIs; versioned
  state/progress events derived from committed records. The web's allowlisted preview shows
  action summaries, bounded mock results, artifacts, tokens/calls, cost ceilings,
  failure/incomplete outcomes and Stop. Tool text is rendered as text. Private provider
  payloads, continuation, object keys and signed storage capabilities never enter this UI.
- One execution POST owns each run. Stop/unmount cancels; Stop during admission retains the
  admitted run identity and cancels before execution. Stream loss triggers GET state/summary
  reconciliation, never another execution POST. Backend generation fences preserve ordinary
  Chat edits/retries/sends and deletion. A master admission kill leaves cancellation,
  diagnostics and authorized state/artifact reads available.
- AH5.4: independent deny switches, bounded fixed-field process counters and persisted
  stuck-run, allocation/cleanup and storage health. Execution logs use fixed outcomes,
  latency and the existing request-scoped logger. Counters have no User/run/model labels;
  process counters reset on restart, while retained health queries remain authoritative.

## Configuration and rollback

| Control                                       | Default / behavior                                                                                              |
| --------------------------------------------- | --------------------------------------------------------------------------------------------------------------- |
| `AGENT_ENGINEERING_USERS`                     | Empty allowlist; no agent admission. Auth-provider IDs, as before.                                              |
| `AGENT_DISABLED=true`                         | Disable agent admission. Runtime `SetControls` also cancels active executions. Ordinary Chat remains available. |
| `AGENT_TOOLS_DISABLED=true`                   | Deny all tools in discovery and dispatch.                                                                       |
| `AGENT_BLOCKED_TOOLS=issue_read,mock.v1.read` | Deny exact named tools independently.                                                                           |
| `AGENT_CONNECTORS_DISABLED=true`              | Deny connector discovery/dispatch independently.                                                                |
| `AGENT_CODE_DISABLED`                         | Defaults true. Setting false cannot enable production Code Mode; production never registers it.                 |
| `AGENT_SANDBOX_DISABLED`                      | Defaults true. Blocks new sandbox commands, preserves destroy/sweep/shutdown.                                   |
| `AGENT_DURABLE_ENABLED=true`                  | Startup rejects unavailable durable mode. No detach or unattended/restart-execution promise.                    |

For deny flags, only literal `false` clears an explicitly supplied denial; malformed values
fail toward denial. Environment changes require a process rollout. Roll back an agent-only
incident by removing the engineering allowlist or setting `AGENT_DISABLED=true`, drain
request owners and retain cleanup/reconciliation services. Do not remove E2B credentials
while cleanup is pending. Read/cancel handlers remain authorized by the original allowlist.
Turning off a tool never reclassifies an uncertain external outcome as safe to retry.

The financial tables are additive. Do not roll back migration 00020 after real funding:
that would destroy balances/receipts. Disable admission and reconcile first. The migration
has a down path for disposable test databases only. Payment/tax/refund integration, refund
adjustment entries, supported-jurisdiction terms and the 24-month financial-retention purge
are still required before collecting money. The current HTTP service has no funding or
paid-provider entry point, so unconfigured billing cannot silently become a free paid run.

## Alerts and incident procedure

The allowlisted `GET /api/agent-operations` reports active/stuck execution, fixed outcome
counters and optional sandbox/storage health. Missing infrastructure fields mean unavailable,
not healthy zero. Poll from authenticated operational tooling; never expose it publicly.
The repository does not install an external monitoring vendor or paging destination.

| Signal / threshold                                                     | Response                                                                                                                                                                                                        |
| ---------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `stuckPersisted > 0` or process `execution.stuck > 0`                  | Disable admission; inspect stable run/generation IDs and terminal state. Request-owned runs have no takeover. Cancel if possible; never blindly replay a claimed invocation.                                    |
| Increase in `providerFailed` / `uncertain`                             | Stop new paid admissions, preserve provider request IDs and bounded usage evidence. Reconcile; no automatic provider retry. Use ordinary Chat explicitly if appropriate.                                        |
| Increase in `denied` or denied egress in the sandbox's policy evidence | Keep tool/connector/Code Mode denied, inspect fixed error classes and the trusted policy boundary. Never expand egress or tool scope as an incident workaround.                                                 |
| `budgetExhausted` increasing                                           | Verify configured token/call/time and financial ceilings against the quote. Do not extend the same run's budget.                                                                                                |
| Sandbox `cleanupPending > 0` / `overdue > 0`                           | Keep sweepers and credentials available; inspect allocation expiry/tag, confirm provider destruction, retain unknown cost until reconciled. Existing repeated-cleanup failure logs carry `alert=true`.          |
| Sandbox `provisioningFailed` increasing                                | Disable sandbox admission; check provider/profile configuration using redacted fixed error classes. Do not replace an uncertain VM creation.                                                                    |
| Storage `failed` increasing or `overdue > 0`                           | Check bounded object validation/upload/commit and sweep evidence. Never expose an uncommitted object or restore a deleted Chat to recover it.                                                                   |
| Billing pending over one hour                                          | Minute reconciliation loop logs `agent billing pending alert`; investigate before the 24-hour escalation point. At the 72-hour deadline, waive unresolved holds; late evidence cannot increase the User charge. |
| Billing reconciliation error                                           | Disable paid admission and repair database/reconciliation access. Never drop a hold or invent zero supplier usage.                                                                                              |

Logs/traces use the existing request correlation and sanitized fixed outcomes. Prompts,
generated code, provider bodies, signed URLs and connector secrets do not belong in
operational logs. Private diagnostic evaluation evidence remains under its original access
and retention boundary. The local drill covers switches, pending usage and cleanup failures;
production alert delivery and supplier invoice ingestion require deployment configuration.

## Verification and inherited evidence

New feature-local tests cover concurrent funding/holds/settlement and changed replay facts,
operation liability exhaustion, unknown-versus-zero usage, UTC-boundary holds, deadline/fault
waivers, exact pricing/cache normalization, independent controls, empty/partial rendering,
Stop during admission and stream-loss reconciliation without re-execution.

`TestAgentProgressArtifactRetrievalAndKillSwitchHTTP` uses real PostgreSQL, Go HTTP, mocked
providers and private in-memory storage. With `LAMBDA_AH5_CLIENT_E2E=1`, it launches
`test/agent-preview.e2e.mts` across the workspace boundary and uses the actual generated
client/SSE parser over HTTP. It covers progress, terminal state, replay without new model
calls, Stop, $0 accounting and authorized/foreign artifact retrieval. Go integration tests
also cover owning disconnect/shutdown, cancellation, supersession, deletion and the ordinary
Chat Credit/publication invariants. This is not a browser interaction recording.

Reproduce after `npm ci` and local PostgreSQL startup:

```powershell
$env:TEST_DATABASE_URL='postgres://lambda:lambda@localhost:55433/lambda?sslmode=disable'
$env:LAMBDA_AH5_CLIENT_E2E='1'
Set-Location apps/api
go test -count=1 ./internal/agent ./internal/usage ./internal/httpapi ./internal/chat ./internal/ai/... ./internal/artifact ./internal/sandbox/...
```

Use the repository-required format → format-check → lint → typecheck sequence, API and SQL
generation checks, plus the web/client feature suites. Check results are recorded in the
issue handoff with the final commit; no paid test is needed for these fixtures.

Final verification: format/format-check, typecheck, API generation/client checks and SQL
generation passed. Web: 39 tests; generated client: 23 tests. Real PostgreSQL-backed agent,
usage, HTTP, Chat, AI, artifact and sandbox suites passed. With CGO and the local UCRT
compiler enabled, race tests passed for agent, usage, HTTP, sandbox and artifact. Root lint
reports only the unrelated existing `apps/api/test/baseline_server_test.go:108` whitespace
finding; changed production/feature-test packages pass lint. Original pilot evidence hashes
and report bytes remain unchanged. No paid infrastructure or model request was made.

Inherited security/evaluation evidence remains authoritative within its stated limits:

- [AH2 trusted dispatch and policy corpus](agent-harness-ah2-acceptance.md), with source
  tests in `internal/agent/policy_*_test.go`.
- [AH3 isolation and residual limits](../adr/0015-e2b-sandbox-boundary.md).
- [AH4 bridge and actual-executor evidence](agent-harness-ah4-code-mode.md).
- [Original fifteen-pair pilot](agent-harness-ah44-pilot-results.md) and
  [diagnostic root causes](agent-harness-ah44-diagnostic-results.md), unchanged.
- [AH5.1 context/continuation evidence](agent-harness-ah51-context.md).

Paid checkout, tax/refund processing, actual invoice reconciliation, production paging,
provider-hosted continuation and a stronger-model evaluation are not proven by mocks. Code
Mode's original quality qualification remains open; no corpus or acceptance threshold was
weakened. This packet supports review of the bounded development release, not a claim that
all paid production activation requirements have been satisfied.
