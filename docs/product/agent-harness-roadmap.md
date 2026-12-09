# Agent Harness, Tool Runtime & Sandbox Roadmap

- Date: 2026-12-09
- Status: Proposed delivery plan; no milestone is complete or approved by this document.
- Source: [Agent Harness PRD](agent-harness-prd.md), supplied 2026-12-09.
- Baseline: `go-migration` at `dc1f746`; planning branch `docs/agent-harness-roadmap`.
- Delivery owner: Lambda / Go backend. Security, product/billing, web, and Vevo owners must be assigned during AH0.

This roadmap turns the PRD's AH0–AH8 gates into ordered, issue-sized work. It preserves the distinction between a bounded agent MVP and durable production agents. Dates and staffing are deliberately unset: AH0 must establish capacity and external contract availability before scheduling delivery. Milestone IDs are stable planning identifiers, not GitHub issue numbers.

## Release boundaries

| Release             | Required milestones                | Available behavior                                                                                                                       | Restrictions                                                                                                                  |
| ------------------- | ---------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------- |
| Engineering harness | AH0–AH1                            | Scripted, request-scoped agent runs against mocks; bounded direct calls and accurate terminal outcomes                                   | Internal only; no production connector, hostile-code executor, or paid availability                                           |
| Agent MVP           | AH0–AH5                            | Read-only research, approved sandbox computation and artifact generation, progress and cancellation; direct tools and measured Code Mode | Request owns execution; disconnect cancels; no crash recovery or external writes; paid access requires approved agent billing |
| Vevo-backed MVP     | MVP plus AH6-I                     | Same bounded product behavior using the published Vevo inference API                                                                     | Does not imply workflow, queue, detach, or background execution support                                                       |
| Durable agents      | MVP plus AH6-I, AH6-D and AH7      | Browser-independent runs, replayable progress, tested recovery, approvals and controlled side effects                                    | Enable each write-capable tool only after its reconciliation and approval tests pass                                          |
| Scaled production   | AH8 after the release being scaled | Measured capacity, bounded multi-tenant operation and tuned cost                                                                         | No speculative worker pools, sharding, consensus, or runtime replacement                                                      |

The MVP may ship with an authorized local provider adapter before Vevo is ready. Both OpenAI and Anthropic semantic fixtures are required; live-provider claims require separate authorized evidence. An unavailable Vevo API blocks its integration gate, not AH1–AH5. An executor that fails its security gate stays disabled and blocks the corresponding MVP capability; direct-tool fallback does not count as completion of Code Mode.

## Current repository and decisions to reconcile

The baseline already has Chat ownership, generation claims, idempotent paid history changes, partial completion persistence, context checkpoints, image Attachments, R2 storage and generated HTTP/SSE clients. It has no production agent domain, tool-call protocol in `ai.Model`, general-purpose artifact contract, durable workflow integration or job queue.

| Observed boundary                                                                                                                                                       | Roadmap consequence                                                                                                                                                                                                             |
| ----------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [`ai.Model`](../../apps/api/internal/ai/ai.go) yields text through `Stream`; requests contain text and images only                                                      | AH0 specifies typed invocation results, tool calls/results, continuation and usage; AH1 adds them through the existing `ai` owner while keeping ordinary completion and title callers working                                   |
| [`ARCHITECTURE.md`](../../apps/api/ARCHITECTURE.md) assigns Chat history and final answer persistence to `chat`                                                         | Approve the agent owner and publication operation first; agent code never writes Chat-owned history directly or bypasses generation checks                                                                                      |
| [ADR 0004](../adr/0004-rewrite-backend-in-go.md) defers Rust to evidence-backed queued compute                                                                          | The supplied PRD proposes a broader Vevo inference/workflow boundary. AH0 must record an explicit amendment/superseding decision before implementing that integration; this roadmap does not silently override the accepted ADR |
| [`CONTEXT.md`](../../CONTEXT.md) defines an Attachment as a Message image; [ADR 0006](../adr/0006-attachments-in-r2-with-direct-upload.md) validates image-only uploads | AH0 decides ownership and retention for non-image agent artifacts. AH3 reuses authorized storage operations without treating arbitrary sandbox output as an existing image Attachment or weakening image validation             |
| [ADR 0008](../adr/0008-idempotent-chat-requests.md) binds ordinary paid mutations to their history transaction                                                          | Define agent admission and settlement separately; preserve one Credit per committed ordinary history change, free titles, and existing retry/refund behavior                                                                    |
| Run states, routes, entity layout, effect classes and numeric evaluation thresholds are proposals in the PRD                                                            | Ratify them in AH0; logical entities are not an instruction to create a table, package or interface for each noun                                                                                                               |
| Vevo planning agreements and queue/workflow capabilities are supplied requirements, not verified shipped APIs                                                           | Obtain pinned artifacts from their owners; record supported versions and missing capabilities before integration                                                                                                                |

Use [canonical domain vocabulary](../../CONTEXT.md) and [domain-document conventions](../agents/domain.md). Production backend code stays in `apps/api`; the web uses `packages/api-client` and never reads PostgreSQL. Follow the existing lock order, owner operations and sqlc/Goose conventions. Never hold a database transaction across a provider, tool, sandbox or workflow call.

## Dependency order

```text
AH0 → AH1 → AH2 ┬→ AH3 ─┐
               └→ AH4 ─┴→ AH5 → Agent MVP

AH1 + approved/published Vevo inference contract → AH6-I
Agent MVP + AH6-I + published workflow/queue contracts → AH6-D → AH7
Measured bottlenecks in the selected release → AH8
```

AH3 and AH4 can proceed independently after AH2 if the selected Code Mode executor is separate from E2B. If Code Mode uses E2B, AH4 also depends on AH3's relevant isolation controls. Research can overlap after its scope and spend ceiling are approved. AH6-I may proceed alongside AH2–AH5; it must pass the same provider contracts and early persistence/cancellation rules. AH6-D only specifies and adapts to available durable infrastructure; AH7 proves end-to-end recovery.

Basic authorization, bounded context/output, budgets, cancellation, invocation persistence and final-state correctness start in AH1. AH5 deepens those controls and exposes the complete user experience; it is not permission to defer foundational safety until the end. AH2 hardens the shared tool boundary before real connectors or executors are enabled.

## Milestone backlog and exit gates

Every item below starts uncompleted. IDs can be used in GitHub issue titles; create implementation issues using the [issue tracker conventions](../agents/issue-tracker.md) when work is scheduled. Use `needs-triage` while a decision or external contract is missing, and `ready-for-agent` only once dependencies, scope, acceptance evidence and test commands are concrete. Keep this roadmap's IDs in the issues and link their evidence back here.

### AH0 — Architecture, threat model and feasibility

**Entry:** Supplied PRD and current checkout. **Owners:** Go lead, security, product/billing, web and Vevo counterparts. **PRD:** §§3, 5–12, 14, 16–18.

- [ ] **AH0.1 — Reconcile ownership and lifecycle.** Produce AH-ADR1 and AH-ADR5 covering proposed `internal/agent`, Chat publication, start idempotency, identities, terminal transitions, lock order, request disconnect, cancellation/finalization races, edits/retries/future Branches, deletion and tombstones. Specify how active runs are superseded. Decide general artifact ownership separately from image Attachments. Extend the backend placement guide before adding a new owner; update domain vocabulary only for accepted terms.
- [ ] **AH0.2 — Define security and capability policy.** Produce the threat model and AH-ADR4: native/direct/MCP/Code Mode dispatch share authorization; classify effects, destinations and data disclosure; define scoped/revocable bridge capabilities, schema/output limits, network policy, retention and the approval taxonomy. External writes remain disabled for the MVP.
- [ ] **AH0.3 — Run executor feasibility spikes.** Record E2B Go API/SDK feasibility and lifecycle/network/resource guarantees in AH-ADR3. Compare actual Cloudflare Code Mode, a separate hardened executor and a restricted E2B profile in AH-ADR2. Measure cold/warm starts, cancellation, CPU/memory limits, egress bypass attempts, credential canaries, bounded RPC/output, deployment, licensing, cost and supported persistence/replay capabilities. Do not select an executor on mock results or promise snapshots/live-process resume without evidence.
- [ ] **AH0.4 — Freeze inference and external contracts.** Specify the extension within `ai` and OpenAI/Anthropic fixtures for complete tool calls, tool-result pairing, stop reasons, continuation and usage certainty. Obtain pinned Vevo DP/ADR/conformance artifacts and workflow/queue availability notes; identify differences from the draft's proposed limits and acknowledge the ADR 0004 conflict. Record AH-ADR7's inference portion without inventing future workflow APIs.
- [ ] **AH0.5 — Approve evaluation, spend and rollout policy.** Produce AH-ADR8 and a staged AH-ADR6 decision: mock-only defaults, any authorized live-test spend ceiling, initial resource caps, fixture corpus, success rubric, statistical comparison, rollout/kill switches and named owners. Record paid agent pricing as unresolved until explicitly approved. Inventory existing Lambda Evals support before creating evaluation infrastructure.

**Exit evidence:** Reviewed decisions distinguish accepted requirements, chosen proposals and unresolved questions; threat model and actual feasibility results accepted by the responsible owners; state/race matrix and versioned mock fixtures checked in; each next implementation issue has an owner, dependency and measurable gate. Pin precedent source revisions/releases and licenses. No placeholder production packages or production executor activation during planning. Billing and external-service readiness may remain open only where a later release gate explicitly blocks their use.

### AH1 — Bounded harness with deterministic tools

**Entry:** AH0 ownership, lifecycle, inference contract and baseline safety decisions accepted. **Owner:** Go backend. **PRD:** §§6, 9, 11–12.

- [ ] **AH1.1 — Add semantic invocation support within `ai`.** Implement typed completed calls/results, provider call identities, stop/error outcomes, continuation and usage fields with mock/local adapters. Preserve the existing text-stream consumers in Chat, titles and compaction. Include OpenAI and Anthropic protocol fixtures; provider-hosted tool execution stays unsupported.
- [ ] **AH1.2 — Persist run and invocation state.** Add only justified migrations/sqlc queries and owner operations for canonical User/Chat binding, configuration version, start deduplication, step/invocation/attempt identities, authoritative invocation results and one terminal outcome. Publish final Chat results through the Chat owner with generation/supersession checks. Persist before tool dispatch; perform no external I/O inside transactions.
- [ ] **AH1.3 — Implement the synchronous bounded loop.** Add mock read-only tools and the minimal registry/dispatcher with schema and scope enforcement. Repeat completed model/tool steps under hard step, call, input/output, deadline, concurrency and spend bounds; stop on refusal, malformed protocol, no progress, failure, cancellation or exhaustion. Initially keep tools serial unless the fixture requires bounded parallelism.
- [ ] **AH1.4 — Expose engineering start/state/cancel/events.** Use authenticated Go HTTP/SSE and the generated client; define explicit agent mode and request ownership, accurate incomplete output, deterministic shutdown and disconnect cancellation. Reconcile cancellation with terminal persistence and clean up local work. No detached goroutine masquerading as durable execution.

**Exit evidence:** Scripted zero-, one- and multiple-call tasks finish correctly. Partial/invalid/interrupted calls never dispatch; incomplete or unrecorded invocations cannot cause effects. PostgreSQL tests prove duplicate starts, terminal races, generation supersession/deletion and ownership. Budget/no-progress, refusal, cancellation/deadline, shutdown and leak tests pass. Existing Chat, title, Credit and SSE behavior remains unchanged. APIs expose no approvals or unsupported durable states as working capabilities.

### AH2 — Trusted tools and read-only MCP

**Entry:** AH1; accepted capability model and an approved connector target. **Owner:** Go backend with security review. **PRD:** §§7.1, 7.5, 8.2–8.3.

- [ ] **AH2.1 — Complete registry and discovery.** Version tool names, schemas/contracts, backends, capabilities, effects, retry classes, timeouts and resource caps. Add scoped, paginated discovery and bounded metadata; unauthorized tools are not discoverable.
- [x] **AH2.2 — Enforce one dispatch boundary (local native mock only).** Native mock dispatch enters `agent.Service.DispatchTool`, which derives User/Workspace/Chat/run/generation/config from persisted run state, checks the current publication before dispatch and before result release, requires the exact committed invocation/call ID and canonical argument digest, applies the fixed versioned read-only descriptor, validates the run-bound typed output, and emits redacted correlation audit fields. A durable per-run `reserved`/`completed` record admits at most four backend executions; exact completed calls replay, while unknown reservations remain reserved and uncertain commits stay explicitly unconfirmed. The bounded timeout context must still be live before output can commit. This is local admission and result replay for a read-only mock, not an AH7 effect journal or recovery engine. MCP/Code Mode/activity adapters must call this same boundary when implemented. No connector/runtime, external effect, live smoke or disclosure is enabled; those gates remain open.
- [x] **AH2.3 — Add a trusted read-only connector.** Evaluate the maintained official MCP Go SDK/transports; use configured servers rather than arbitrary model-supplied URLs. Keep OAuth/service credentials in trusted infrastructure. Exercise a deterministic mock and one explicitly approved real connector; bound discovery, schemas, timeouts and returned payloads. _Local progress:_ the adapter pins the real GitHub MCP v2.3.0 tool catalog by digest, the server binary by absolute path and SHA-256, and host-derived arguments; the opt-in `TestGitHubMCPLiveSmoke` passed once against real GitHub on 2026-12-09 under owner authorization (1 run, 2 read calls, 1.2 s, $0; see `apps/api/ARCHITECTURE.md`).
- [x] **AH2.4 — Verify policy across entry points.** Run the same negative authorization/schema/destination fixtures against native calls and MCP, and reuse them for the later Code Mode bridge and durable activities. Keep external-write and sensitive/irreversible classes disabled. _Local progress:_ one shared table-driven corpus (`internal/agent/policy_*_test.go`) passes against the native mock and the deterministic MCP fixture connector, including disabled external-write/sensitive classes; reusable by AH3/AH4 bridges and AH7 activities via `policyScenario.entry`. The real-connector row is satisfied by the authorized #94 live smoke on 2026-12-09; see `apps/api/ARCHITECTURE.md`.

**Exit evidence:** Cross-User access, spoofed IDs, unauthorized discovery, revoked scopes, malicious MCP metadata, invalid schemas, output flooding and exfiltration attempts fail closed. Prompt injection cannot expand capabilities. Audits correlate calls without recording secrets or full payloads. One real read-only connector passes a bounded authorized smoke test; mock-only evidence does not close that gate.

### AH3 — E2B sandbox and authorized artifacts

**Entry:** AH2; accepted E2B feasibility/security gate and artifact ownership contract. **Owners:** Go backend, storage and security. **PRD:** §§8, 11.1, 15.

- [ ] **AH3.1 — Implement the replaceable E2B boundary.** Lazily create, execute, inspect, stop and destroy run-owned sandboxes using the accepted supported integration. Pin templates/configuration. Enforce no cross-User reuse, independently bounded CPU/memory/wall time/storage/processes/output/files/network and restricted port exposure at the actual boundary.
- [ ] **AH3.2 — Implement approved file transfer and publication.** Authorize inputs and destinations, reject traversal/symlinks/archive bombs, validate types/size/checksum and persist generated artifact bytes in R2 through the accepted owner. Store canonical User/run references and incomplete status; an ephemeral file or successful upload alone is not a committed artifact. Preserve existing image Attachment validation.
- [ ] **AH3.3 — Implement teardown and loss handling.** Persist allocation/expiry/cleanup records; destroy on cancellation, timeout and expiry, and retry orphan cleanup without requiring the future queue. Persist needed artifacts before step success. Reconstruct only from committed inputs/versioned templates; expose explicit incomplete outcomes when recovery is unsupported.
- [ ] **AH3.4 — Exercise the real isolation boundary.** Test credential canaries, bridge token scope/revocation, private/metadata destinations, DNS/redirect escapes, runaway processes/output and forbidden artifact reads on the configured E2B environment.

**Exit evidence:** An approved file-processing task creates a retrievable owner-only artifact. Cancellation, timeout, sandbox loss, failed upload/commit and failed destroy never report false success or leak reusable credentials. Real isolation/egress tests pass; cleanup retries and operational alerts are demonstrated. Pause/resume, snapshots and live-process recovery remain unavailable unless separately proven.

### AH4 — Isolated Code Mode

**Entry:** AH2 and accepted executor decision/security spike; relevant AH3 controls if using E2B. **Owners:** Go backend, security and evaluation. **PRD:** §§7.2–7.4, 14.

- [ ] **AH4.1 — Implement the selected isolated executor.** Expose one bounded Code Mode tool and a narrow discovery/schema/invoke API. Accept the chosen JavaScript subset or bounded TypeScript transpilation; never run untrusted code in the Go process or an assumed-safe Node `vm`.
- [ ] **AH4.2 — Route every RPC through trusted dispatch.** Bind a short-lived revocable capability to run/sandbox/operation/audience/budget. Recheck permissions and destinations on each call. Bound parallel calls, CPU/memory/time, transcript and result size; keep intermediate data out of model context unless selected for the result. A result exceeding the limit fails explicitly or becomes an authorized artifact reference.
- [ ] **AH4.3 — Preserve direct tools and future replay identity.** Keep simple/direct calls as a supported path and fallback. Correlate nested logical calls and input digests in trusted records; specify nondeterministic time/random/discovery treatment. Do not claim durable replay from a request-local journal or allow non-idempotent external writes.
- [ ] **AH4.4 — Compare equivalent tasks.** Run direct tools and Code Mode against the same versioned chains, fan-out and large-payload filtering fixtures, then the approved bounded live suite. Report paired task success, calls/tokens, latency distributions, per-success cost and failure causes with configuration and commit provenance.

**Exit evidence:** The actual executor passes injection, capability replay/revocation, credential, network, output flood, infinite loop and fan-out tests. AH0-ratified evaluation gates pass; proposed PRD targets are at least 30% median fewer model calls on composition tasks and at most 5 percentage points absolute success degradation, with uncertainty reported. A latency/cost regression needs an explicit accepted threshold/tradeoff. No benefit claim from hand-picked demos, fewer calls alone or unapproved thresholds.

### AH5 — Context, accounting and complete MVP experience

**Entry:** AH1–AH4 capability gates; approved paid-agent policy before paid activation. **Owners:** Go backend, web, product/billing and evaluation. **PRD:** §§4, 6.3, 11, 14–15, 18.

- [ ] **AH5.1 — Complete bounded context policy.** Select messages and tool catalogs progressively, preserve tool call/result pairs and opaque provider/model-specific continuation, compact without losing required protocol blocks and use authorized artifact references for large results. Bind private continuation to the User/provider context; exclude it from UI/logs. Keep existing ordinary Chat checkpoints intact.
- [ ] **AH5.2 — Implement approved run budgets and accounting.** Aggregate per-invocation tokens/cache usage, sandbox time, tool costs and storage with certainty (`final`, `partial`, `unknown`), preserving zero versus absent and bounded raw provider usage. Implement admission reservation and idempotent settlement only under the accepted pricing decision. Define cancellation, partial/unknown usage, paid retry and exhaustion behavior and user-visible spend limits. Mocks or explicitly authorized test budgets remain the default until approval.
- [ ] **AH5.3 — Finish the generated API and run UI.** Show action summaries, progress, bounded tool results, artifacts, accurate failure/incomplete state, cost limits and Stop. Version events, persist bounded milestones and distinguish transient text from retained progress; reconcile state after stream errors. Keep a single request-scoped execution connection for MVP and make disconnect cancellation clear. Preserve ordinary Chat streaming and define edits/retries/deletion against active runs.
- [ ] **AH5.4 — Gate and operate the MVP.** Add independent controls for agent mode, individual tools/connectors, Code Mode, sandbox backend and later durable execution. Add redacted logs/traces, bounded metrics and runbooks for provider failure, stuck runs, denied egress, cleanup/storage errors and uncertain usage. Exercise kill switches and ordinary Chat fallback.

**Exit evidence:** Provider continuity and compaction fixtures, large-input/output limits, settlement concurrency and budget exhaustion tests pass. Cross-workspace E2E covers research, sandbox artifact retrieval, Stop/disconnect, failure/incomplete rendering, supersession and deletion without duplicate Chat charges or late overwrites. Both provider semantic suites pass; any live-provider limitation is stated. Security and evaluation evidence from AH2–AH4 is included in the release packet. Paid availability stays blocked without AH-ADR6 approval. MVP explicitly makes no unattended/restart-recovery promise.

### AH6 — Published Vevo inference and durable contracts

**Entry:** AH0's integration decision and actual versioned service contracts. **Owners:** Lambda Go backend and Vevo counterparts. **PRD:** §§5, 9–10, 16.

- [ ] **AH6-I.1 — Freeze and negotiate the inference boundary.** Pin published versions and cross-repo fixtures for invocation/attempt/run correlations, capabilities, complete parallel tool calls, provider continuation, usage certainty, terminal records and aggregate limits. Confirm the real values rather than copying the draft's proposed DP2 caps. Unknown versions/features fail explicitly.
- [ ] **AH6-I.2 — Implement the Vevo adapter within `ai`.** Use the supported backend invocation API, not a fake browser SSE consumer. Separate core inference events from delivery projection. Preserve opaque state and tool IDs, enforce bounded sinks/backpressure, and distinguish invocation cancellation, run cancellation and observer loss. Do not request detach until supported and durable mode is enabled.
- [ ] **AH6-I.3 — Prove record, usage and cancellation behavior.** Commit authoritative results idempotently before acknowledgement and before effectful dispatch; reconcile lost acknowledgements and late reports against the current generation/attempt. Compare local and Vevo adapters on the same OpenAI/Anthropic fixtures, then an authorized real service integration. Title/short compaction calls stay local initially.
- [ ] **AH6-D.1 — Freeze the durable activity contract.** After workflow/queue APIs exist, specify stable activities, versioning, leases/epochs/fencing, timeout/retry classes, approval signals/timers, journal ownership, acknowledgement and cross-store reconciliation in AH-ADR7. Define which cleanup work may use the queue directly and which scheduling belongs solely to workflow activities; never dispatch one activity through both paths.
- [ ] **AH6-D.2 — Add the narrow durable adapter.** Wire only required workflow/queue capabilities and conformance fixtures. Lambda retains policy/business state and trusted activities; Vevo owns generic workflow history, and the queue owns delivery. No second workflow engine in Go and no placeholder adapter for an unpublished API.

**Exit evidence:** AH6-I closes independently when mock and real backend conformance pass for both providers, missing/unknown usage, signed continuation, interrupted calls, bounded aggregate records, slow consumers, cancellation/completion races and stale reports. AH6-D closes only when the published workflow/queue contracts and adapter tests prove the required capabilities. Neither inference record recovery nor queue delivery is proof of run durability; AH7 remains mandatory.

### AH7 — Durable runs, approvals and side-effect reconciliation

**Entry:** Agent MVP plus AH6-I and AH6-D; accepted concurrency/retention/billing/approval decisions. **Owners:** Go backend, Vevo workflow/queue, web, security and operations. **PRD:** §§6–11, 14–15, 18.

- [ ] **AH7.1 — Execute through durable activities.** Checkpoint invocation, dispatch, artifact, sandbox and finalization outcomes. Resume from authoritative records under stable activity versions and fenced worker ownership; bound queues and retries. Reconcile business-state/workflow/queue commits and acknowledgements. Run external work outside deterministic replay and database transactions.
- [ ] **AH7.2 — Journal nested tool effects.** Record logical call identity/digest, attempts, approval and result for native/MCP/Code Mode calls. Replay committed results only on identity/digest match. Use remote idempotency keys/operation IDs when supported; classify the remote-success/local-record-loss gap as unknown and require reconciliation before an unsafe retry. Record/constrain nondeterministic inputs affecting Code Mode replay.
- [ ] **AH7.3 — Add approval pauses and controlled writes.** Implement the approval API/UI with exact action, target, impact, canonical digest, actor, tool version, expiry and single consumption. Reauthorize at execution; denial is an explicit tool result. Changed arguments, revoked permissions, expiry and stale workers invalidate execution. Release worker capacity and unnecessary sandbox resources during waits; enable only tools with proven effect semantics.
- [ ] **AH7.4 — Detach execution and add replayable observation.** Separate start/observer lifecycles, implement versioned monotonic event cursors, retention/expired-cursor handling and authoritative state convergence. Slow/disconnected observers cannot block workers. Explicit cancellation records intent, prevents new work, propagates cancellation and exposes uncertainty; browser disconnect alone leaves a durable run running.
- [ ] **AH7.5 — Prove recovery and operate it.** Inject crashes before/after provider or connector response, journal commit, artifact commit, acknowledgement, lease expiry, approval and terminal publication. Include duplicate delivery, stale workers, lost sandboxes, deletion, retry/supersession, service outage and graceful shutdown. Update runbooks/alerts for workflow/queue outage, unknown effects, stuck approval, event lag and orphan resources.

**Exit evidence:** Browser close/reopen resumes progress; tested worker crashes converge to recorded success, explicit incomplete/unknown or classified safe retry. Stale workers cannot commit or newly authorize work. No blind repeat of uncertain non-idempotent effects and no duplicate settlement. Approval/cancel/revocation races and cross-store reconciliation pass on real infrastructure. Systematically explore the transition model, including broken variants where warranted, and state assumptions. Existing sweep cleanup moves to retryable queue jobs only when that queue is available and verified. Durable controls stay disabled until all recovery gates pass.

### AH8 — Capacity and measured optimization

**Entry:** A functional release with demonstrated bottlenecks, accepted SLOs and representative workload. **Owners:** Go backend, operations and evaluation. **PRD:** §§13–15.

- [ ] **AH8.1 — Establish capacity and cost baselines.** Run versioned multi-User mixed workloads for ordinary Chat, direct tools, Code Mode, sandbox cold/warm starts and durable runs where enabled. Report p50/p95/p99 latency, task success, first-token/tool latency, queue wait, CPU/memory, storage/cleanup, provider usage and cost per successful task.
- [ ] **AH8.2 — Optimize measured limits.** Add bounded parallel tools or worker pools only where profiles justify them. Enforce per-User admission, fairness and infrastructure quotas without changing Credit semantics. Preserve ordered/conflicting effect execution, bounded RPC fan-out and terminal correctness.
- [ ] **AH8.3 — Validate soak and failure operation.** Exercise provider/executor/connector/storage/workflow outages, overload, slow observers, lease loss, cleanup backlog, shutdown and kill switches under multi-tenant load. Compare before/after profiles and cost; publish capacity limits, alerts, recovery procedures and rollback criteria.
- [ ] **AH8.4 — Qualify service decomposition and trust isolation.** After AH5.4 and AH8.1, build experimental topologies that split the agent orchestrator, trusted tool service, credential broker, sandbox controller and telemetry collector out of the integrated backend, which stays the reference and fallback. Compare them on paired agent outcomes (task success, terminal states, run duration, calls, cost per successful task) and fault injection. Record an evidence-backed adopt/reject decision per boundary; a production split amends `ARCHITECTURE.md` §7 through an ADR.

**Exit evidence:** Reproducible throughput/latency/cost improvements with success/security/recovery gates still passing, resource stability through the agreed soak period and tested on-call runbooks. Record known limits and the supported operating envelope. No new runtime, custom isolation, consensus or sharding without a separate evidence-backed decision.

## Decision and external dependency gates

These are future approval/research checkpoints required by the PRD, not approvals requested to create this roadmap.

| Gate    | Required decision/evidence                                                                                                                           | Needed before                                               |
| ------- | ---------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------- |
| AH-ADR1 | Agent ownership, identities, lifecycle, Chat publication and generation races                                                                        | AH1 implementation                                          |
| AH-ADR2 | Selected Code Mode isolation/transpilation/deployment model and measured tradeoffs                                                                   | AH4 implementation/activation                               |
| AH-ADR3 | E2B lifecycle, templates, egress, resource enforcement, residency and cleanup guarantees                                                             | AH3 implementation/activation                               |
| AH-ADR4 | Capabilities, registry/MCP/RPC policy, effects, destinations, revocation and approval taxonomy                                                       | AH2; approval execution in AH7                              |
| AH-ADR5 | Persistence/event contract, artifact ownership, retention, deletion and cancellation races                                                           | AH1 storage/API; refine for AH5/AH7                         |
| AH-ADR6 | Authorized test budgets first; then pricing, reservations, settlement and uncertainty policy                                                         | Live paid evaluations; paid agent availability respectively |
| AH-ADR7 | Proposed local inference portion in ADR 0014; reconcile ADR 0004 and pin Vevo inference contract; later workflow/queue activity and fencing contract | AH0.4 proposal only; AH6-I; AH6-D/AH7 respectively          |
| AH-ADR8 | Versioned evaluation suite, statistical rules, spend/resource caps, release flags and rollout thresholds                                             | Real execution/evaluation and each release                  |

If an external contract is unavailable, mark its issue blocked with the missing published capability and responsible service owner; continue independent mock/local work. Do not manufacture conformance results, market a mock as integration, or resolve an open architecture/security/billing decision through an incidental implementation choice.

## Evidence and verification for every milestone

Close a milestone only with linked implementation issues/PRs, accepted decisions, pinned fixture/configuration versions, commit, exact commands/results, redacted security/fault findings, performance/cost results where applicable and a limitation statement. Store evaluation/spike reports under `docs/research/` using descriptive filenames when those reports exist; store accepted ADRs under `docs/adr/` using the repository's next available numbers and map them to the stable AH-ADR IDs. Do not create empty reports, ADRs, packages or test categories in advance.

Implementation PRs run the repository's required sequence:

```sh
npm run format
npm run format:check
npm run lint
npm run typecheck
# Run the feature-relevant tests; npm test covers workspace and script suites.
npm test
```

After HTTP changes, also run `npm run check:api-generated`; after SQL query changes, run `npm run check:db --workspace @lambda/api`. Include feature-local PostgreSQL concurrency tests for ownership/idempotency/settlement/locks; Go race/leak checks for owned concurrency; fuzz/property tests for hostile parsers and state/accounting invariants where warranted. Backend tests sit beside their code or in `apps/api/test` for black-box HTTP coverage, web/client tests stay in their workspace's feature suites, and root `test/` is only for cross-workspace E2E. Real executor/connector/Vevo and paid evaluations are separately gated, bounded and reported; mock tests cannot substitute for those gates.

Keep logs/traces redacted and sampling bounded. Never use User/run/invocation IDs as high-cardinality metric labels. Track active runs, denials/failures, usage uncertainty, budget exhaustion, provisioning/cleanup, replay lag and orphan resources as each capability is added.

## PRD coverage

| PRD requirement group                                                           | Owning milestones                                                              |
| ------------------------------------------------------------------------------- | ------------------------------------------------------------------------------ |
| G1 useful bounded agents; user journeys and ordinary Chat preservation (§§2, 4) | AH0–AH5; ordinary Chat regressions at every implementation milestone           |
| G2 provider independence; semantic calls, continuation and Vevo (§§6, 9)        | AH0.4, AH1.1, AH5.1, AH6-I                                                     |
| G3 composition, discovery, MCP and direct fallback (§7)                         | AH2, AH4; replay effects in AH7.2                                              |
| G4 isolation, credentials, network, tenant/data boundaries (§8)                 | AH0.2–AH0.3, AH2–AH4; durable authority in AH7                                 |
| G5 workflow, queue, recovery, approvals and unknown effects (§10)               | AH6-D, AH7                                                                     |
| G6 matched evaluation, performance, cost and optimization (§14)                 | AH0.5, AH4.4, AH5.4, AH8                                                       |
| Run/step persistence, artifacts, APIs/events/UI and accounting (§11)            | AH0.1, AH1–AH3, AH5; durable replay/approvals in AH7                           |
| Ownership, Go placement, SQL/API generation and test layout (§12)               | AH0.1 and every implementation milestone                                       |
| Observability, flags, cleanup and operational readiness (§15)                   | Start at AH1/AH2, extend in AH3/AH5, complete recovery operations in AH7/AH8   |
| Open decisions, source ledger and definitions of done (§§16–18)                 | AH0 decisions/source pinning; release boundaries and evidence gates throughout |

## GitHub tracking

Published 2026-12-09. [Parent tracker and agent pickup protocol](https://github.com/Glioh/lambda/issues/82) is the live execution index. Each child has scope, acceptance criteria, verification, native blocking relationships and handoff instructions. GitHub is authoritative for current status; no implementation is completed by publication.

Initial agent-ready proposal tasks: [AH0.1](https://github.com/Glioh/lambda/issues/83), [AH0.2](https://github.com/Glioh/lambda/issues/84), [AH0.5](https://github.com/Glioh/lambda/issues/86). Other tasks retain `needs-triage` until prerequisite evidence and applicable owner/external-service gates are satisfied. Owner approval of a proposed decision is separate from drafting it.

| Milestone                                                                                                 | Work items                                                                                                                                                                                                                                                                                                 |
| --------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [AH0 Architecture, threat model and feasibility](https://github.com/Glioh/lambda/milestone/1)             | [AH0.1 #83](https://github.com/Glioh/lambda/issues/83), [AH0.2 #84](https://github.com/Glioh/lambda/issues/84), [AH0.3 #87](https://github.com/Glioh/lambda/issues/87), [AH0.4 #85](https://github.com/Glioh/lambda/issues/85), [AH0.5 #86](https://github.com/Glioh/lambda/issues/86)                     |
| [AH1 Bounded harness with deterministic tools](https://github.com/Glioh/lambda/milestone/2)               | [AH1.1 #88](https://github.com/Glioh/lambda/issues/88), [AH1.2 #89](https://github.com/Glioh/lambda/issues/89), [AH1.3 #90](https://github.com/Glioh/lambda/issues/90), [AH1.4 #91](https://github.com/Glioh/lambda/issues/91)                                                                             |
| [AH2 Trusted tools and read-only MCP](https://github.com/Glioh/lambda/milestone/3)                        | [AH2.1 #92](https://github.com/Glioh/lambda/issues/92), [AH2.2 #93](https://github.com/Glioh/lambda/issues/93), [AH2.3 #94](https://github.com/Glioh/lambda/issues/94), [AH2.4 #95](https://github.com/Glioh/lambda/issues/95)                                                                             |
| [AH3 E2B sandbox and authorized artifacts](https://github.com/Glioh/lambda/milestone/4)                   | [AH3.1 #96](https://github.com/Glioh/lambda/issues/96), [AH3.2 #97](https://github.com/Glioh/lambda/issues/97), [AH3.3 #98](https://github.com/Glioh/lambda/issues/98), [AH3.4 #99](https://github.com/Glioh/lambda/issues/99)                                                                             |
| [AH4 Isolated Code Mode](https://github.com/Glioh/lambda/milestone/5)                                     | [AH4.1 #100](https://github.com/Glioh/lambda/issues/100), [AH4.2 #101](https://github.com/Glioh/lambda/issues/101), [AH4.3 #102](https://github.com/Glioh/lambda/issues/102), [AH4.4 #103](https://github.com/Glioh/lambda/issues/103)                                                                     |
| [AH5 Context, accounting and complete MVP experience](https://github.com/Glioh/lambda/milestone/6)        | [AH5.1 #104](https://github.com/Glioh/lambda/issues/104), [AH5.2 #105](https://github.com/Glioh/lambda/issues/105), [AH5.3 #106](https://github.com/Glioh/lambda/issues/106), [AH5.4 #107](https://github.com/Glioh/lambda/issues/107)                                                                     |
| [AH6 Published Vevo inference and durable contracts](https://github.com/Glioh/lambda/milestone/7)         | [AH6-I.1 #108](https://github.com/Glioh/lambda/issues/108), [AH6-I.2 #109](https://github.com/Glioh/lambda/issues/109), [AH6-I.3 #110](https://github.com/Glioh/lambda/issues/110), [AH6-D.1 #111](https://github.com/Glioh/lambda/issues/111), [AH6-D.2 #112](https://github.com/Glioh/lambda/issues/112) |
| [AH7 Durable runs, approvals and side-effect reconciliation](https://github.com/Glioh/lambda/milestone/8) | [AH7.1 #113](https://github.com/Glioh/lambda/issues/113), [AH7.2 #114](https://github.com/Glioh/lambda/issues/114), [AH7.3 #115](https://github.com/Glioh/lambda/issues/115), [AH7.4 #116](https://github.com/Glioh/lambda/issues/116), [AH7.5 #117](https://github.com/Glioh/lambda/issues/117)           |
| [AH8 Capacity and measured optimization](https://github.com/Glioh/lambda/milestone/9)                     | [AH8.1 #118](https://github.com/Glioh/lambda/issues/118), [AH8.2 #119](https://github.com/Glioh/lambda/issues/119), [AH8.3 #120](https://github.com/Glioh/lambda/issues/120)                                                                                                                               |

## First executable work

Start with AH0.1 and AH0.2: propose the lifecycle/ownership and threat-model decisions against the current checkout, including the artifact-vs-Attachment boundary and the ADR 0004 conflict. Then scope executor spikes and authorized evaluation budgets, obtain published Vevo artifacts, and use the published issues above for dependency-ready slices. This planning change does not approve those decisions, execute paid spikes, provision sandboxes, or claim any agent feature has shipped.
