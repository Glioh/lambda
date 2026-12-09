# Lambda — Agent Harness, Tool Runtime & Sandbox

**Product requirements document (PRD)**  
**Status:** Draft for engineering review; prior architectural agreements are identified separately from proposed implementation choices.  
**Date:** 2026-12-09  
**Owner:** Lambda / Go backend  
**Proposed repository path:** `docs/product/agent-harness-prd.md` (adapt to the repository's actual domain-document convention)  
**Related systems:** Vevo inference data plane (DP0–DP7), Vevo compute runtime, future Vevo durable workflow engine, future standalone Rust distributed job queue.

## 1. Executive summary

Lambda will evolve from request-scoped chat completions into a secure, provider-independent agent platform. A user can ask an agent to research, interact with authorized tools, write and execute code, manipulate files, and produce artifacts. The agent can make multiple model invocations and, after durable execution is integrated, continue independently of a browser connection, pause for approval, and recover from worker failures.

Lambda owns the agent's decisions and application policy. Vevo owns inference transport and reusable execution infrastructure. Tools are executed by Lambda's trusted dispatch layer or by an isolated execution environment, never by the Vevo inference data plane. The initial general-purpose sandbox is E2B; programmatic tool composition follows Cloudflare Code Mode and Anthropic's code-execution-with-MCP pattern. The Code Mode runtime implementation is an explicit research decision, not a commitment to a particular JavaScript engine or Cloudflare deployment.

The project can start now against local/mock inference and execution adapters. Neither the Vevo durable workflow engine nor the distributed job queue is a prerequisite for the first bounded, request-scoped agent. Durable background execution is a separate release gate, not a promise of the initial harness.

## 2. Problem and product objectives

Today a conventional chat completion handles one model response. Multi-step work needs a runtime that selects available tools, interprets model tool requests, enforces authorization, executes tools, incorporates results, and repeats until a terminal outcome. Naive function calling sends each intermediate result through the model, increases token use and inference latency, and can expose excessive data. Naive sandboxing risks credential theft and uncontrolled external side effects. Naive retries can duplicate actions or spend credits twice.

### 2.1 Goals

- **G1 — Useful agents:** complete bounded multi-step research, file-processing and coding tasks using authorized tools and model invocations.
- **G2 — Provider independence:** support OpenAI and Anthropic through one semantic interface without depending on provider-hosted tools or a proprietary agent loop.
- **G3 — Efficient tool composition:** permit model-generated JavaScript/TypeScript-shaped programs to discover and compose tools, filter intermediate data, and reduce inference round trips.
- **G4 — Security by construction:** isolate generated code; keep reusable credentials outside execution environments; enforce resource, tenant, network and side-effect policy independently of the model.
- **G5 — Recoverability:** deliver durable agent runs, replayable progress and explicit unknown-side-effect handling when Vevo workflow and queue contracts are available.
- **G6 — Measurable performance:** compare direct tools versus Code Mode using reproducible workloads, real task success, model calls, tokens, latency, infrastructure cost and failures.
- **G7 — Preserve Lambda's existing chat behavior:** retain ordinary chat as a first-class path; introduce agent mode without silently changing existing message, generation or credit semantics.

### 2.2 Non-goals

- Building a model provider, inference scheduler, new compute engine, workflow engine, consensus protocol or distributed queue inside Lambda.
- Executing tools, provisioning agent sandboxes or applying application policy inside Vevo's inference data plane.
- Building custom microVM isolation before the E2B option is evaluated; running untrusted JavaScript in the Go process.
- Requiring full agent support in DP0–DP7 or blocking Vevo's ordinary chat migration on the harness.
- Fully autonomous irreversible operations, unrestricted network or credentials, automatic arbitrary external writes, or a universal exactly-once claim.
- Multi-agent swarms, arbitrary user-installed plugins, generalized RAG, browser automation at scale, or cross-host sandbox migration in the initial release. These may be separate initiatives.

## 3. Decision register

| ID  | Decision                                                                                                                                                                                                 | Status                                               |
| --- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------- |
| A1  | Agent harness, agent-specific orchestration, tool policy, context policy, application authorization and billing live in Lambda's Go backend.                                                             | Agreed                                               |
| A2  | Vevo Rust owns individual inference invocations, bounded compute kernels and a future durable workflow runtime. Inference is not a workflow or agent.                                                    | Agreed                                               |
| A3  | Separate Rust distributed job queue owns durable dispatch, admission, leases, fencing, retry delivery and worker recovery; PostgreSQL-first direction.                                                   | Agreed direction; queue contract pending             |
| A4  | Use E2B initially for general-purpose sandboxing, behind a replaceable interface.                                                                                                                        | Agreed direction; security/capability spike required |
| A5  | Use a Cloudflare Code Mode-inspired, provider-neutral programmatic tool interface; progressive discovery, filtered outputs and trusted connector RPC.                                                    | Agreed direction                                     |
| A6  | Long-lived service credentials, provider keys, database credentials and user OAuth tokens remain in trusted infrastructure.                                                                              | Agreed                                               |
| A7  | Vevo DP tool transport belongs in core DP1 for both OpenAI and Anthropic; tool execution remains Go-owned.                                                                                               | Approved in Vevo planning                            |
| A8  | Invocation IDs/attempts, opaque run correlations, per-invocation consumer-loss policy, core events versus delivery projection, continuation state and per-invocation usage are the integration boundary. | Approved in Vevo planning                            |
| A9  | Existing ordinary chat credit and generation rules remain unchanged until a separate agent billing policy is approved.                                                                                   | Agreed preservation; agent pricing unresolved        |
| P1  | Separate lightweight Code Mode execution profile from general-purpose sandbox profile; evaluate actual Cloudflare runtime versus alternatives.                                                           | Proposed; executor not selected                      |
| P2  | Initial harness uses local/mock adapters and a synchronous bounded runner; durable integration follows.                                                                                                  | Proposed                                             |
| P3  | Use an agent domain package, explicit state transitions, bounded tool concurrency and a replayable run event projection.                                                                                 | Proposed; validate against repo architecture         |
| P4  | Start with read-only tools; gate writes and other side effects behind approvals and durable reconciliation.                                                                                              | Proposed release restriction                         |
| P5  | Benchmark thresholds, sandbox resource caps, retention, approval taxonomy and agent charging model.                                                                                                      | Proposed / open                                      |

The Vevo planning decisions above describe a target contract, not proof that any DP feature has shipped. Additional recommended hardening (aggregate record budgets, cancellation races, continuation privacy, raw usage preservation and complete-call dispatch) must be reconciled with the eventual Vevo ADR and conformance fixtures before integration.

## 4. Users and user journeys

| Journey                  | Required behavior                                                                                                                                      |
| ------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------ |
| Ordinary chat            | Generate a response without allocating a sandbox or starting a durable agent workflow. Preserve current SSE and generation contracts.                  |
| Research agent           | Discover authorized search and repository tools, fetch data, filter results with Code Mode and produce a cited report.                                 |
| Coding / data agent      | Create a sandbox on demand, read approved inputs, execute code, run tests, persist outputs to authorized object storage, and deliver artifacts.        |
| Approval-required action | Present exact action, target and impact; pause; resume only on a valid approval bound to that action. Denial must be handled as an explicit result.    |
| Long-running task        | Once durable mode ships, close and reopen the browser, resume progress from an event cursor, cancel explicitly, and recover work after a worker crash. |

The MVP covers read-only research, bounded local computation and sandbox file generation. Durable background runs, approvals for external writes and crash recovery have their own gates. UI must distinguish these capabilities rather than imply unsupported background execution.

## 5. System architecture

```mermaid
flowchart TB
  UI[Next.js UI] -->|Authenticated HTTP and run events| API[Lambda Go API]
  API --> CHAT[Existing chat domain]
  API --> AG[Agent run and harness domain]
  AG --> AI[Lambda inference client / policy]
  AI -->|Single invocation, typed events| INF[Vevo Rust inference data plane]
  INF --> PROVIDERS[OpenAI / Anthropic / future providers]
  AI -. initial local adapter .-> PROVIDERS
  AG --> CTX[Context policy]
  CTX -. optional bounded kernels .-> COMPUTE[Vevo compute runtime]
  AG --> DIS[Trusted tool dispatcher]
  DIS --> CM[Isolated Code Mode executor]
  CM -->|Scoped tool RPC| DIS
  DIS --> SB[General-purpose E2B sandbox]
  DIS --> CONNECT[Trusted connectors / credential broker]
  CONNECT --> EXT[External APIs / MCP]
  AG --> DB[(PostgreSQL application state)]
  AG --> ART[Authorized artifact / attachment service]
  ART --> R2[(Object storage)]
  AG -. future workflow client .-> WF[Vevo durable workflow engine]
  WF -. future dispatch .-> Q[Standalone distributed queue]
  Q -. activity work .-> AG
```

The diagram is logical, not a deployment prescription. Trusted connectors and the sandbox manager are Lambda-owned capabilities; an executor or connector can later be deployed separately if isolation or performance requires it. The job queue is not an RPC hop on every model token or tool call.

### 5.1 Ownership and dependencies

| System              | Owns                                                                                                                     | Explicitly does not own                                            |
| ------------------- | ------------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------ |
| Lambda `chat`       | Existing Chat and Message lifecycle, history and generation rules, final chat publication                                | A generic workflow engine or raw provider wire formats             |
| Lambda agent domain | Agent runs, steps, model selection policy, budgets, tool selection, context, run-level cancellation, application results | Distributed consensus or provider SSE decoding                     |
| Lambda `ai`         | Inference adapter boundary, routing and capabilities; local/Vevo implementations as needed                               | Agent policy, billing decisions or tool dispatch                   |
| Trusted tool layer  | Registry, discovery, validation, capability authorization, credentials, execution, audit, approvals                      | Model decisions or durable workflow scheduling                     |
| Code Mode           | Bounded composition of authorized tools through isolated code                                                            | Broad credentials, arbitrary network or authoritative run state    |
| E2B adapter         | Sandbox provision, file/command execution, lifecycle and resource controls                                               | Chat state, authoritative history or credential storage            |
| Vevo inference      | Upstream connections, decoding, normalization, invocation lifecycle, bounded recovery records and usage                  | Agent loops, tool execution, run state, pricing, sandbox lifecycle |
| Vevo workflow       | Generic durable workflow history, activities, timers, signals, recovery and versioning                                   | Lambda-specific tool authorization, agent reasoning or chat policy |
| Standalone queue    | Dispatch, ownership leases, fencing, backpressure and job delivery                                                       | Tool semantics, workflow history or agent state                    |
| PostgreSQL / R2     | Authoritative Lambda metadata and large artifact bytes, respectively                                                     | Ephemeral execution state alone as proof of committed results      |

Lambda may submit simple non-workflow background tasks directly to the queue when that system exists. Workflow-related scheduling is mediated by the workflow runtime's activity contract. Avoid double scheduling the same activity through both paths.

## 6. Agent harness requirements

### 6.1 Run lifecycle

A **run** is one user-authorized task. An **invocation** is one model execution within a run. An **attempt** identifies one execution attempt of an invocation or activity. Tool calls and tool executions have their own stable identities. Do not conflate these IDs or reuse a successful invocation ID for a new paid inference.

Proposed states: `created`, `running`, `waiting_approval`, `cancelling`, `completed`, `failed`, `cancelled`, `budget_exhausted`. A durable mode may also expose `queued` and `recovering`; transient worker ownership should not be confused with user-visible state. An uncertain external side effect is a distinct tool outcome and blocks unsafe automatic continuation until reconciled. Each run has exactly one authoritative terminal state; partial outputs can remain accessible with an explicit incomplete marker.

```mermaid
stateDiagram-v2
  [*] --> Created
  Created --> Running
  Running --> WaitingApproval
  WaitingApproval --> Running: approved or denied result
  Running --> Cancelling
  WaitingApproval --> Cancelling
  Cancelling --> Cancelled
  Running --> Completed
  Running --> Failed
  Running --> BudgetExhausted
  Created --> Cancelled
```

State names and transition semantics are proposals; lock order, supersession, deletion and recovery races must be specified in AH0. In particular, cancellation is a request, not proof that a provider or external service stopped.

### 6.2 Execution loop (normative behavior)

1. Authenticate the initiating user, authorize the workspace and chat, validate configuration, establish budget and create a run using an idempotent start operation.
2. Build a bounded input from the trusted system policy, conversation, available tool metadata, prior completed tool results and model-specific continuation items. Record model and tool-registry versions used by the step.
3. Invoke the configured inference adapter with an invocation identity, attempt and deadline. Collect typed content events and provisional user-visible progress.
4. Persist the authoritative invocation result and usage with conditional/idempotent writes. Never dispatch external side effects based solely on unrecorded or incomplete streamed arguments.
5. If the result requests tools, validate all completed calls; enforce scope, approvals, budgets, dependency ordering and concurrency limits. Execute independent calls in bounded parallel groups; run conflicting or ordered writes sequentially. Store results correlated to the original provider tool IDs.
6. Append structured tool-result messages and provider continuation state unchanged where required; apply context policy; repeat. Stop on final answer, refusal, cancellation, timeout, budget exhaustion, irrecoverable protocol error or a policy-defined no-progress limit.
7. Persist terminal outcome, reconcile usage, publish the final answer through the owning chat domain and finalize/clean up resources. Publish artifacts through authorized storage APIs.

For MVP the browser request owns execution, and loss of the request cancels active work. Durable mode detaches the run from any browser request. An observer disconnect must not implicitly stop a durable run.

### 6.3 Context policy

Lambda owns selection and ordering of messages, tool catalogs, context compaction, artifact references, continuation state, prompt caching strategy and model capability decisions. Vevo may perform tokenization or other mechanical kernels only on explicitly authorized inputs. Do not put all tool schemas or raw tool outputs in every prompt. Preserve tool call/result pairing and provider-required continuity; compaction must not silently remove required protocol blocks. Large intermediate results can be retained outside the context and selectively retrieved. Treat retrieved files, web content and connector output as untrusted data, not new instructions.

## 7. Tool runtime and Code Mode

### 7.1 Trusted tool registry and dispatcher

Each registered tool has a stable name, version, description, input/output schema or documented output contract, execution backend, required capability, effect class, timeout, resource limits and retry classification. The registry exposes only tools allowed for the authenticated user, workspace, run configuration and current policy. Progressive discovery never reveals tools the user cannot use.

All dispatch paths (direct model tool call, Code Mode RPC, MCP connector or internal activity) use the same authorization and execution boundary. The dispatcher validates inputs against the registered schema, checks permissions and resource ownership, reserves budget, binds identity and approval to the actual operation, executes through a selected adapter, and returns a typed result with a bounded display summary and optional artifact reference. No dispatch path trusts model-supplied user IDs or tenant identifiers. Never give generated code unrestricted SQL, filesystem host access or a generic unrestricted HTTP client.

Initial effect classes (proposed): `read`, `sandbox_local`, `external_write`, `sensitive_or_irreversible`. Read-only calls may still disclose data; scopes and output destinations remain enforced. External writes default to disabled in the early MVP. Later, approvals are action-specific, single-use, expiring and tied to a canonical argument digest, actor, tool version and target. Recheck authorization at execution; changing arguments invalidates an approval.

### 7.2 Programmatic composition

The model sees a normal tool such as `codemode` with a bounded `code` string. The code executes in an isolated runtime with a deliberately narrow typed API to discover tools, inspect schemas and invoke permitted operations. Only approved tool calls cross a trusted RPC boundary; intermediate payloads stay in the executor when possible. Return a bounded result and/or artifact references to the model. Retain sufficient audit metadata in trusted storage without indiscriminately logging sensitive intermediate data.

Example (illustrative API, not an implementation contract):

```typescript
const repos = await tools.github.listRepositories({ limit: 20 });
const selected = repos.filter(r => r.updatedRecently);
const results = await Promise.all(
	selected.slice(0, 5).map(async r => {
		const issues = await tools.github.listIssues({ repository: r.name, limit: 25 });
		return { name: r.name, open: issues.filter(i => i.state === "open").length };
	}),
);
return results.filter(r => r.open > 0);
```

This reduces model round trips, not necessarily tool RPC count. It is a hypothesis to measure. Support ordinary direct tools alongside Code Mode for simple tasks, approval-sensitive operations, debugging and fallback. The provider only sees a tool definition, arguments and a tool result; Vevo needs no Code Mode-specific execution capability. Reject provider-executed tools unless a future explicitly authorized capability supports them.

### 7.3 Executor selection spike (AH0/AH4)

Compare (a) actual Cloudflare Code Mode / Dynamic Workers with a narrow trusted bridge to Lambda; (b) a separate hardened lightweight JavaScript runtime/service; (c) E2B with a restricted Code Mode profile, if enforceable. Do not assume a Node `vm`, in-process interpreter or bare container is a sufficient hostile-code security boundary. Avoid committing to two production isolation providers until cost, latency, security and maintainability are measured. If TypeScript is accepted, use an explicit bounded transpilation step or a documented JavaScript subset.

Required spike evidence: cold/warm start distributions, memory and CPU limits, hard timeout and cancellation, outbound-network enforcement including DNS/redirect/private endpoints, RPC capability scope and revocation, connector credential non-exposure, parallel-call limits, transcript/result limits, deployment complexity, license, supported SDKs, pause/replay behavior, and cost per representative task. Fail closed if a candidate cannot meet the threat model. Keep the provider-neutral tool contract even if the actual Cloudflare package is chosen.

### 7.4 Replay and tool-side effects

Program execution and workflow recovery are separate concerns. In durable mode, checkpoint/replay trusted tool RPCs with stable logical call identities and an input digest, not just the outer `codemode` call. A completed journal entry can return its recorded result on replay. A mismatched operation or argument digest must fail closed; do not silently replay a different action. Nondeterministic values influencing replay (time, random values, discovery snapshots) must be recorded, constrained, or treated as a fresh explicit execution.

A crash between remote execution and local recording leaves an **unknown outcome**. Where supported, pass a stable idempotency key to the external service and reconcile using remote operation identifiers. Otherwise do not blindly retry non-idempotent actions. Surface reconciliation or human intervention. In the first Code Mode release, keep non-idempotent external writes disabled; durable approval pauses and side-effect replay are separate gates.

### 7.5 MCP

MCP is a connector protocol, not the orchestration engine. Lambda hosts or connects to permitted MCP servers via trusted adapters, validates tool metadata and responses, and enforces the same scope and side-effect policy as native tools. Do not expose arbitrary MCP server URLs or credentials from the sandbox. Discovery is paginated and scoped, with timeouts, schema size limits, versioning and explicit connector configuration. Evaluate the official Go SDK and supported transports during AH2; avoid a custom protocol implementation if an adequate maintained client exists.

## 8. General-purpose sandbox and security

### 8.1 E2B adapter and lifecycle

E2B is the preferred first external isolation backend for Python, shell, files, tests and other general-purpose compute. Provide a narrow sandbox capability interface: create, execute, read/write approved files, stop process, inspect status, destroy; pause/resume and snapshots are optional capabilities, verified rather than assumed. Provision lazily, associate the sandbox with the authorized run/workspace, reuse only under that ownership and policy, and revoke/destroy when expired or cancelled. No cross-tenant reuse. Retain a cleanup record and sweep orphans when direct teardown fails.

The sandbox filesystem and live processes are disposable execution state. Persist required artifacts and durable references outside E2B before marking steps complete. Reconstruct lost sandboxes from a versioned template and committed inputs/checkpoints when supported; do not promise a live-process resume or snapshot recovery without tested guarantees. The Go backend integrates using a supported API/SDK or a narrowly scoped adapter if needed; validate Go integration feasibility in the spike.

### 8.2 Trust boundaries

- Trusted: Lambda's authorization, run state, credential broker, dispatcher, accounting and storage services; scoped Vevo/queue infrastructure as defined by service contracts.
- Untrusted: model output, user code, retrieved content, tool result content, MCP metadata, generated programs, sandbox processes and files, public network responses.
- Provider keys stay in the trusted inference service selected for an invocation. WorkOS credentials, database/R2 secrets and connector OAuth tokens stay in trusted services. Do not mount host credentials or copy them into environment variables, source files, logs, snapshots or prompts.
- Code Mode defaults to no unrestricted network. General-purpose sandbox defaults to restricted egress; explicit network capabilities and approved package acquisition may be added only after enforcement testing. Block metadata services, private/internal endpoints, DNS rebinding, redirect escapes and unauthorized cross-tenant destinations. Control exposure of sandbox ports.
- A sandbox may possess a short-lived, narrowly scoped, revocable invocation capability for the trusted bridge, not an unrestricted connector credential. Treat it as readable by untrusted code; constrain audience, run, sandbox, operation, lifetime and budget server-side. Do not rely on secrecy inside the sandbox.
- Enforce CPU, memory, wall-clock, storage, process, output, file-count, network, tool-call and concurrency limits at the actual resource boundary. Do not rely on prompts or in-code timers as hard enforcement.
- Artifact transfers are authorized, size-bounded, content-validated and tied to tenant/run ownership. Avoid path traversal, symlink escapes, archive bombs, cross-tenant object references and arbitrary URL fetches. Use scoped storage operations; signed URLs are bearer capabilities and must be short-lived and constrained.
- Redact logs and traces; keep prompts, credentials, raw continuation state and full tool payloads out of operational logs. Separate user-visible summaries from protected audit data and define retention/deletion.

### 8.3 Threat model and required evidence

| Threat                              | Control                                                                   | Release evidence                                                                    |
| ----------------------------------- | ------------------------------------------------------------------------- | ----------------------------------------------------------------------------------- |
| Prompt injection via retrieved data | Dispatcher policy independent of model text; destination and scope checks | Adversarial fixtures cannot trigger unauthorized read/write/exfiltration            |
| Credential theft                    | Brokered calls, scoped capability tokens, no reusable secret in sandbox   | Canary credentials absent from env/files/results/logs/snapshots                     |
| Tenant escape / ID spoofing         | Canonical user identity, scope checks, no trust in supplied IDs           | Cross-user run, tool, event, file and artifact access denied                        |
| Network bypass                      | Executor-enforced policy and trusted egress                               | DNS, redirects, metadata, private IP and unauthorized destinations blocked          |
| Unbounded code / tool fan-out       | Independent time, CPU, memory, queue and budget limits                    | Infinite loop, output flood and fan-out fixtures terminate within limits            |
| Duplicate external effects          | Idempotency, journal, fencing, unknown outcome reconciliation             | Crash-point and retry tests prove no blind repeat of uncertain writes               |
| Stale approval / worker             | Bind action digest and epoch; recheck permissions                         | Revoked, modified, expired and stale requests denied                                |
| Sandbox or artifact loss            | Durable metadata and committed artifacts outside sandbox                  | Lost sandbox yields recoverable or explicit incomplete outcome, never false success |

Security gates apply to real adapter integration, not only mocked implementations. A sandbox provider's marketing or microVM technology is not by itself evidence that Lambda's credential and egress policy is correct.

## 9. Vevo integration contract

Vevo's DP0–DP7 plan remains independently useful for ordinary chat. The harness consumes the future backend invocation interface when implemented; it does not route internal agent calls through a fake browser SSE connection. Until then, use a local or mock implementation of Lambda's semantic inference interface. No DP milestone is expanded to build the harness.

| Contract     | Lambda requirement / Vevo behavior                                                                                                                                                                                                                                                                                                                  |
| ------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Identity     | Go-assigned invocation ID and attempt; purpose; opaque run ID and step. Vevo does not interpret agent run state. Go decides whether a late report is current.                                                                                                                                                                                       |
| Input        | Prepared messages, supported tool definitions and tool choice, tool-result messages, limits and authorized provider/model context. DP1 text/tools for both providers; vision DP3 by approved reference.                                                                                                                                             |
| Events       | Core `vevo.inference.v1` structured events (start, content blocks and deltas, usage, terminal reason/continuation); browser SSE projection separate. Preserve provider tool IDs, ordering, parallel calls and completed arguments.                                                                                                                  |
| Dispatch     | Vevo parses bounded JSON argument completion; Lambda validates tool schema and policy. Partial, invalid or interrupted tool calls never execute. Wait for recorded invocation before external side effects initially.                                                                                                                               |
| Consumer     | Browser SSE and in-process test sink in DP1; future authenticated backend gRPC `Invoke` is a documented contract, not a shipped dependency. Bounded sink and explicit backpressure.                                                                                                                                                                 |
| Cancellation | `on_consumer_loss: cancel                                                                                                                                                                                                                                                                                                                           | detach`; ordinary chat cancels. `detach` unavailable until supported; future Go-initiated Cancel RPC. Distinguish invocation cancellation from run cancellation and observer disconnect. |
| Record       | One authoritative terminal outcome per attempt; acknowledgement separate from inference completion. Go commits idempotently, then acknowledges. Vevo stores unacknowledged invocation records, not workflow/run history.                                                                                                                            |
| Continuation | Preserve opaque provider/model-specific signed or reasoning items, ordering and required fields; bind to authorized tenant and provider context. Exclude raw items from browser projection and logs. No cross-provider translation.                                                                                                                 |
| Usage        | Normalized per-invocation token fields, provider request ID, certainty (`final`, `partial`, `unknown`); distinguish zero from absent. Preserve bounded provider-specific usage where contract supports it. No Credits or price policy inside Vevo.                                                                                                  |
| Limits       | Proposed DP2 calibration: 8 MiB prepared input (image references separate), 512 KiB total tools, 256 KiB per call arguments, 1 MiB per input tool result, 64 calls per invocation, 1 MiB terminal record. Aggregate streaming budget must ensure record fits including continuation/encoding; no silent truncation. Confirm actual negotiated caps. |

Vevo's adapter may return typed errors for unknown protocol events and unsupported capabilities. Lambda must not convert unsupported/malformed tool output into a successful action. `recorded`/`record_pending` refer to invocation record acknowledgement, not completion of the agent run or a saved chat answer. Title generation and short compaction calls remain Go-local initially; future agent invocations may use Vevo as backend support becomes available.

### 9.1 Contract tests and change management

Exchange versioned fixtures for parallel tool calls, tool results, signed continuation, usage absence, incomplete blocks, aggregate caps, provider errors, cancellation-versus-completion and late reports. Include OpenAI and Anthropic mock responses. Maintain capability negotiation and compatibility policy; unsupported schema versions or features fail explicitly. Cross-repo CI should consume pinned contract fixtures or published artifacts rather than private runtime internals. Reconcile with Vevo ADR 0007 and DP0 integration section once available.

## 10. Durable orchestration and distributed execution

Lambda defines agent-specific workflow behavior and implements trusted activities; Vevo supplies generic durable execution. The standalone queue supplies work delivery and worker ownership where the workflow design requires it. Do not add a second independent durable workflow engine in Go. An initial local run store and explicit transitions are application state, not a generalized replay engine.

Durable workflow activities include inference invocation, tool dispatch, artifact commit, approval wait/signal, sandbox lifecycle operations and finalization. Each activity has stable identity, bounded execution, timeout, retry classification and version. The workflow records decisions and activity outputs necessary for recovery. Provider requests and connector operations occur outside database transactions and deterministic replay code. A worker lease/epoch fences stale owners; queue delivery may be at least once. Fencing does not magically undo an already issued external request.

Keep Lambda's authoritative business state (user, run, permissions, credit ledger, visible outputs) distinct from the workflow journal (execution history) and queue (delivery). Define a reconciliation protocol for failures between these stores before enabling durable mode; avoid pretending cross-service transactions are atomic. Acknowledge only after the receiving authoritative write succeeds, and use stable identities/conditional writes to make repeats safe. On restart, inspect recorded invocation and tool outcomes; re-execute only operations classified safe or externally reconciled. A retry that incurs new provider cost is subject to explicit usage/budget policy.

Cancellation: mark intent durably, stop admission of new activities, propagate cancel to active inference/executors, reconcile uncertain effects, and finalize once terminal status is established or uncertainty is explicitly exposed. A timeout or browser close does not imply an external operation was rolled back. Approval pauses should release worker execution capacity and unnecessary sandbox resources where safe.

## 11. Persistence, APIs and frontend

### 11.1 Data ownership (proposed logical entities)

| Entity                         | Purpose                                                                                              |
| ------------------------------ | ---------------------------------------------------------------------------------------------------- |
| Agent run                      | Owner/workspace/chat binding, configuration version, status, budget and terminal outcome             |
| Agent step / invocation record | Run correlation, invocation and attempt identity, provider result references, usage and continuation |
| Tool execution / RPC journal   | Logical call ID, argument digest, effect class, approval, attempts, result or unknown outcome        |
| Run event                      | Monotonic per-run sequence, event version, bounded sanitized payload                                 |
| Approval                       | Actor, target, canonical argument digest, expiry, decision, consumption                              |
| Sandbox allocation             | Backend identity, owner, lifecycle, lease/expiry, cleanup state, artifact references                 |
| Artifact metadata              | Owner, run, storage key, checksum, size, content type and retention                                  |

This is not a prescribed table-per-entity schema. Use existing domain owners and transactions where appropriate, and justify each new entity. Keep large outputs in R2 through existing storage/attachment capabilities; enforce ownership in PostgreSQL. Do not persist long-lived connector secrets in run records. Define retention, deletion, tombstones and cleanup for events, snapshots, approvals, invocation records and artifacts.

### 11.2 API and SSE

Proposed routes (align with existing generated HTTP API and canonical Chat IDs during AH0):

- `POST /api/chats/{chatId}/runs` — idempotent authorized start with explicit agent mode.
- `GET /api/runs/{runId}` — authoritative run state and authorized result summary.
- `GET /api/runs/{runId}/events` — versioned SSE progress, with cursor/replay in durable mode.
- `POST /api/runs/{runId}/cancel` — idempotent cancellation intent.
- `POST /api/runs/{runId}/approvals/{approvalId}` — authorized decision (durable approval phase).

Events are run-scoped, not raw provider events. Proposed types: `run.started`, `step.started`, `model.delta`, `tool.requested`, `tool.started`, `tool.completed`, `tool.failed`, `approval.required`, `artifact.created`, `run.completed`, `run.failed`, `run.cancelled`. Persist durable, replayable milestones in a monotonic event sequence; coalesce or make transient token deltas explicitly non-replayable if needed. Reconnect must converge to an authoritative state even when individual token deltas were not retained. Bound event storage and delivery buffers; slow observers do not block a durable worker indefinitely. Authenticate every read, replay and mutation. Existing normal chat SSE remains intact until a separately versioned migration.

UI displays action summaries, progress, artifacts, approvals, explicit failures, incomplete outputs and stop controls. Do not expose raw secrets, opaque provider state or unnecessary tool payloads. An incomplete answer must not be rendered as successful merely because a stream ended. Edits, retries, branching and deletion need a documented interaction with active agent runs; late results may not overwrite a superseding chat generation.

### 11.3 Accounting

Current ordinary chat operations consume one Credit when the history change commits; title generation is free. Do not change that rule in this project without approval. Agent runs may involve many paid invocations, tools, sandbox seconds and storage costs; an agent charging model is unresolved. Before paid agent rollout, define admission reservation, budget enforcement, idempotent settlement, cancellation/unknown usage behavior, retry policy and user-facing cost limits. Use unique invocation/attempt records to prevent duplicate settlement. No price or Credit logic in Vevo. Initial engineering fixtures use mocks or explicitly authorized test budgets; no unlimited paid run by default.

## 12. Repository implementation constraints

The `go-migration` branch's `AGENTS.md` and `apps/api/ARCHITECTURE.md` are the baseline observed on 2026-12-09. Re-read them and current local branch before changing code. The actual checkout may contain newer decisions.

- Production Go code belongs in `apps/api`; the web uses the generated HTTP/SSE client, not PostgreSQL. Use existing domain owners: `chat`, `ai`, `usage`, `auth`, `user`, `project`, `attachment`, `storage`, `httpapi`.
- Propose an independently meaningful `internal/agent` domain for run lifecycle. Tool runtime, sandbox and connector boundaries may become separate packages if their lifecycle and security justify them. Do not create empty package scaffolds or generic `manager`, `helpers`, `common` packages. Extend the architecture guide before adding a new owner.
- Use pgx/sqlc and Goose conventions already in the backend. SQL under `database/queries/<owner>/`, schema in `migrations/`; cross-domain writes through owner operations, shared transactions only where justified. Preserve the established chat lock order and generation/idempotency rules. Never hold a database transaction across external inference or tool calls.
- Keep request state local, bound channels/queues, define goroutine ownership and cancellation, and make shutdown deterministic. Use the existing `ai` boundary for provider and Vevo clients rather than inventing a competing router.
- Prefer narrow interfaces at real external boundaries (inference, tool executor, sandbox provider, workflow client) with behavior-driven test doubles. Avoid wrapper repositories and speculative interfaces for every internal function.
- Follow `AGENTS.md`: format, format-check, lint, typecheck and relevant tests; regenerate/check API clients after HTTP changes and check SQL generation after query changes. Respect feature-local test placement and existing end-to-end conventions.

## 13. Milestones and acceptance gates

Milestone numbering AH0–AH8 is proposed. Each milestone closes only against reproducible evidence and a documented limitation statement. Gates below are requirements for the milestone, not assertions that code exists.

| Milestone                        | Deliverable                                                                                                                                    | Gate / dependency                                                                                                                                                                                                               |
| -------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| AH0 — Architecture and research  | ADRs, threat model, state machine, repository ownership, Vevo contract review, Code Mode and E2B feasibility plans, baseline evaluation design | Review approved decisions vs open decisions; mock OpenAI/Anthropic fixture contract; no production executor until threat model/spike accepted                                                                                   |
| AH1 — Bounded harness            | Go agent loop, local/mock inference, run/step identity, direct tool registry, cancellation, terminal persistence                               | Scripted 1–N tool-call tasks succeed; malformed/partial calls never dispatch; duplicate starts, cancellation, budget and no-progress tests pass; ordinary chat unchanged                                                        |
| AH2 — Trusted tools and MCP      | Authorized discovery, schema validation, dispatcher, read-only connector, credential boundary, audit                                           | Cross-tenant/unauthorized/invalid requests denied on every dispatch path; read-only mock and one approved real connector proven; external writes disabled                                                                       |
| AH3 — General-purpose sandbox    | E2B adapter, lifecycle, approved file transfers, resource limits, artifact publication                                                         | Real isolation/egress/canary tests pass; cancellation, timeout, cleanup and lost-sandbox cases yield correct outcomes; no reusable credentials exposed                                                                          |
| AH4 — Code Mode                  | Selected isolated executor, discovery API, typed tool RPC, bounded outputs, direct fallback                                                    | Threat tests on actual executor; compare direct tools vs programmatic composition with matched fixtures; demonstrate lower round trips without unacceptable success, latency or cost regression; non-idempotent writes disabled |
| AH5 — Context, budgets and UX    | Context policy, compaction, artifact refs, usage/reservations, run event projection and incomplete UX                                          | Provider continuity fixtures, large input/output and budget tests; explicit approved agent billing before paid availability; chat generation/supersession regression tests                                                      |
| AH6 — Vevo integration           | Versioned inference adapter using supported backend invocation API; future durable workflow activity adapter                                   | Vevo backend API available; mock and real authorized integration fixtures pass; cancellation, usage and late-report races verified; durable engine integration gated on actual contract availability                            |
| AH7 — Durable runs and approvals | Workflow checkpoints, queue integration if required, event replay, approval pauses, recovery and side-effect reconciliation                    | Crash injection across external-call/commit/ack boundaries; stale workers fenced; no blind duplicate writes; disconnect/reconnect and approval/revocation tests pass; durable dependencies ready                                |
| AH8 — Scale and optimization     | Worker pools, quotas, parallel tools, multi-tenant load, cost tuning                                                                           | Demonstrated bottlenecks and measured improvements; soak/failure tests and operational readiness; no consensus/sharding or new runtime without evidence                                                                         |

AH1–AH5 can proceed against mocks or local providers while Vevo DP develops. AH6 inference integration need not wait for the workflow engine. AH7 cannot claim durability until workflow/queue/recovery tests pass. Parallelize research where it reduces risk; do not bypass security or release gates.

## 14. Evaluation and verification

### 14.1 Evaluation plan

Build a versioned fixture corpus covering simple direct calls, dependent tool chains, parallel read fan-out, large retrieved payloads, filtering/aggregation, sandbox code and file artifacts, malformed provider responses, prompt injection, cancellation, approval and failures. Use deterministic mock tools/providers in CI, then a separate bounded paid evaluation with identical tasks and provider/model settings where practical. Log fixture versions, prompt hashes (not raw sensitive prompts), model, run configuration, execution backend and commit. Compare direct tools and Code Mode on equivalent tasks; report distributions and failure reasons, not only averages or hand-picked demos.

| Metric                 | Measure / proposed decision rule                                                                                                                                                                                                            |
| ---------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Task success           | Ground-truth output or rubric; paired comparison and regression analysis. Proposed Code Mode gate: no more than 5 percentage-point absolute degradation on the matched tool-composition suite; report uncertainty and revise with evidence. |
| Model calls and tokens | Count invocations and input/output/cache usage per successful task; proposed initial target: >=30% median reduction in model calls on multi-tool composition tasks, not on all chat traffic.                                                |
| Latency                | End-to-end p50/p95/p99, model TTFT, first tool completion, sandbox cold/warm starts, tool RPC overhead, final persistence; establish baseline before SLOs.                                                                                  |
| Cost                   | Provider usage, sandbox time, connector requests, workflow/queue overhead, storage; cost per successful task and wasted cost on failures.                                                                                                   |
| Correctness            | Tool schema/result pairing, stable IDs, no action on incomplete input, idempotency and single terminal outcome; all deterministic invariant fixtures pass.                                                                                  |
| Security               | Zero successful unauthorized actions in the defined adversarial suite; document scope and unknowns. This is not a guarantee against every attack.                                                                                           |
| Recovery               | After each injected crash, converge to recorded success, explicit incomplete/unknown or safe retry; no blind duplicate non-idempotent action.                                                                                               |

The numeric targets are initial proposed research gates, not established benchmarks or contractual SLOs. AH0 approves suite size, statistical criteria, paid spend ceiling, resource caps and performance thresholds before measurement. Coordinate with Lambda Evals where it avoids duplicate harness/evaluation infrastructure.

### 14.2 Verification techniques

- Unit and table-driven tests for state transitions, schemas, budgets, policy, context and result handling; property tests for transition invariants and call/result identity.
- Go race detector, leak checks, fuzzing of tool JSON/schema boundaries, event cursors and untrusted payload parsing. Bound malformed inputs and test cancellation under concurrency.
- PostgreSQL integration tests for ownership, idempotent start/settlement, terminal CAS, lock order, supersession and deletion. Do not use a mock database as proof of transaction correctness.
- Contract tests across Go and Rust; both provider adapters and malformed/unknown events. Exercise Vevo's documented formal verification results without assuming its proofs cover Lambda's policy.
- Model-check or otherwise systematically explore the new run/approval/cancel/fencing state machine when concurrency and durability warrant it. Include deliberately broken variants; distinguish modeled assumptions from tested production implementation. No blanket requirement for formal methods on every component.
- Fault injection at dispatch, provider response, journal commit, acknowledgement, lease loss, sandbox loss, artifact upload, approval and finalization. Red-team the actual sandbox and trusted bridge. Test graceful shutdown, overload, slow observers and recovery under load.

## 15. Operations and observability

Use structured, redacted logs, low-cardinality metrics and traces with bounded sampling. Correlate run, invocation, step and tool execution IDs in protected logs/traces; do not use per-user/run IDs as Prometheus labels. Metrics: active runs, queue wait, step duration, tool failure and denial classes, sandbox provisioning/cleanup, usage uncertainty, approval wait, budget exhaustion, event replay lag and orphan resources. Define alert and runbook coverage for stuck runs, credential/egress violations, provider outage, unknown side effects, failed cleanup, queue/workflow outage and storage failures. Feature flags allow disabling agent mode, a tool, connector, Code Mode, sandbox backend or durable execution independently without breaking ordinary chat.

## 16. Open questions / required ADRs

| ADR / question                               | Required evidence or decision                                                                                                            |
| -------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------- |
| AH-ADR1 — Agent domain ownership and state   | Fit with current Go architecture, chat supersession and generation rules; run vs invocation IDs and terminal outcomes                    |
| AH-ADR2 — Code Mode executor                 | Cloudflare deployment vs alternative isolation vs restricted E2B, measured security/latency/cost and licensing                           |
| AH-ADR3 — Sandbox lifecycle                  | E2B API/SDK, template versioning, network enforcement, timeouts, pause/resume/snapshot guarantees, cleanup and data residency            |
| AH-ADR4 — Tool capability model              | Registry and MCP discovery, effect classes, output policy, network RPC, revocation, approval taxonomy and sensitive destinations         |
| AH-ADR5 — Run event and persistence contract | Durable vs transient events, cursor retention, cancellation races, artifact retention, chat deletion and audit policy                    |
| AH-ADR6 — Billing                            | Agent pricing, reservations, spend ceiling, uncertain usage, retries, cancellation, settlement and UI disclosure                         |
| AH-ADR7 — Vevo/queue integration             | Actual published invocation and workflow APIs, fencing, identity, activity idempotency, cross-store reconciliation and failure ownership |
| AH-ADR8 — Evaluation and rollout             | Fixture corpus, thresholds, cost allowance, real-provider testing and feature flags                                                      |

Do not resolve these by silently adopting an arbitrary framework. Research established implementations and record trade-offs, alternatives, limitations and source revisions. Ask for approval on changes to agreed architecture, user-visible accounting or security boundaries.

## 17. Precedents and source ledger

Reviewed 2026-12-09 unless marked as follow-up. Public references are precedents, not claims that their architectures can be copied unchanged. Pin source commits/releases during AH0; this draft uses live documentation/branch URLs and does not assert a verified source commit or license for code reuse.

| Precedent                                | Design lesson for Lambda                                                                                                                                     | Source                                                                                                                                                                                                                                                                                                                                          |
| ---------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Cloudflare Code Mode                     | Isolated code execution, typed connector bridge, on-demand tool discovery, explicit step/replay design; evaluate rather than import its platform assumptions | [Architecture](https://developers.cloudflare.com/agents/tools/codemode/how-it-works/), [durable runtime](https://developers.cloudflare.com/agents/tools/codemode/durable-runtime/), [MCP integration](https://developers.cloudflare.com/agents/tools/codemode/mcp/), [source](https://github.com/cloudflare/agents/tree/main/packages/codemode) |
| Anthropic code execution with MCP        | Programmatic discovery/composition and filtering before context; keep Lambda provider-independent                                                            | [Research](https://www.anthropic.com/research/code-execution-with-mcp)                                                                                                                                                                                                                                                                          |
| Anthropic containment                    | Evaluate external credential boundaries, isolation and trust models rather than relying on prompts                                                           | [Containment patterns](https://www.anthropic.com/research/how-we-contain-claude)                                                                                                                                                                                                                                                                |
| OpenAI Codex                             | Separate tool orchestration, approval, sandbox selection and retry policy                                                                                    | [Orchestrator source](https://github.com/openai/codex/blob/main/codex-rs/core/src/tools/orchestrator.rs), [sandboxing source](https://github.com/openai/codex/blob/main/codex-rs/core/src/tools/sandboxing.rs)                                                                                                                                  |
| E2B                                      | External microVM sandbox candidate; verify runtime isolation, lifecycle and egress in Lambda integration                                                     | [Security](https://e2b.dev/security), [sandbox network guidance](https://e2b.dev/resources/run-ai-generated-code-safely), [documentation](https://e2b.dev/docs)                                                                                                                                                                                 |
| Temporal                                 | Durable activity execution separates workflow coordination from fallible external work; explicit retries and idempotency needed                              | [Activities](https://docs.temporal.io/activities)                                                                                                                                                                                                                                                                                               |
| OpenCode / Restate / official MCP Go SDK | Follow-up AH0 comparison: tool registry, context and durable execution patterns; not yet evaluated in this PRD                                               | [OpenCode](https://github.com/anomalyco/opencode), [Restate](https://github.com/restatedev/restate), [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk)                                                                                                                                                                               |
| Lambda                                   | Actual Go ownership and engineering rules                                                                                                                    | [AGENTS.md](https://github.com/Glioh/lambda/blob/go-migration/AGENTS.md), [ARCHITECTURE.md](https://github.com/Glioh/lambda/blob/go-migration/apps/api/ARCHITECTURE.md), [go.mod](https://github.com/Glioh/lambda/blob/go-migration/apps/api/go.mod)                                                                                            |
| Vevo                                     | December 9 approved planning transcript supplied by project owner; DP0–DP7 design not independently verified as committed                                    | Validate against DP PRD, ADR 0007 and conformance ledger in engineering checkout                                                                                                                                                                                                                                                                |

## 18. Definition of done and next action

For **AH0**, the next engineering action is to review this PRD against the current Lambda checkout, validate the document location and domain conventions, reconcile it with Vevo's actual planning docs, conduct the required precedent and executor spikes, and turn the approved milestones into issues with measurable gates. Produce a decision register distinguishing accepted requirements from unresolved proposals. Do not start broad implementation or create placeholder packages until the ownership and security ADRs are reviewed.

For the **agent MVP**, a user can run a bounded read-only research or sandbox artifact task, observe progress, obtain an accurate terminal outcome, stop execution, and verify that tools, credentials, artifacts and spend remain within policy. Ordinary chat is unchanged. Code Mode demonstrates an evidence-based benefit on suitable tasks. MVP does not claim durable unattended execution.

For **durable production agents**, the same run survives permitted browser disconnects and tested worker failures, resumes from authoritative recorded progress, handles approvals and uncertain external effects safely, and reconciles usage without duplicate charges. Release only after AH6–AH7 contracts and fault-injection gates pass.
