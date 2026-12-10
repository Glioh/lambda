# ADR 0016: Restricted E2B Code Mode Executor (AH-ADR2)

- Status: **Accepted for internal AH4 implementation and bounded E2B tests** by the repository owner in the AH4 session; evaluation and production activation remain gated
- Date: 2026-12-09
- Related: [AH4.1 #100](https://github.com/Glioh/lambda/issues/100), [AH0.3 #87](https://github.com/Glioh/lambda/issues/87), [PRD §§7.2–7.4](../product/agent-harness-prd.md), ADRs [0011](0011-agent-tool-capabilities-and-threat-controls.md), [0013](0013-agent-billing-and-test-budget.md), [0015](0015-e2b-sandbox-boundary.md)
- Basis: repository `626f2fa8262b55bd06110ebad0c06804d7ea1544`, [measured E2B spike](../research/agent-harness-e2b-spike.md), current sandbox owner and pinned envd protocol

## Decision

Recommend **JavaScript in the existing restricted E2B boundary**, with a host-driven process
stdin/stdout bridge and no guest Internet access. Use the existing Go sandbox lifecycle,
allocation, profile verification, output limits and cleanup. Do not add a second isolation
provider, a standalone executor service or TypeScript transpilation for the first slice.

The E2B VM is the hostile-code isolation boundary. A JavaScript wrapper and guest process
permissions are convenience mechanisms, never security controls. Assume generated code can
read or modify everything in its VM and forge every bridge message. Run no untrusted code in
the Go process or a host Node process. No Node `vm` boundary is proposed.

The owner explicitly selected "Accept E2B approach and bounded tests" in response to the
AH4 acceptance question, accepting ADR 0016 and the existing metadata/CPU/process/storage
limitations for Code Mode. This authorizes internal implementation and bounded runtime/bridge
security tests within the remaining $10 total E2B ceiling. It does not authorize paid model
evaluations or production activation. The [AH4 implementation report](../research/agent-harness-ah4-code-mode.md)
records actual runtime/bridge evidence and remaining evaluation gates.

The [AH3 isolation closeout](../research/agent-harness-ah3-isolation.md) records passing tests
on the restricted sandbox profile. It supplies the AH3 dependency evidence, with the same
metadata and quota exceptions, but does not validate the proposed Code Mode runtime/bridge.

## Why this candidate

| Candidate                                    | Evidence available                                                                                                                                                                                    | Decision                                                                       |
| -------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------ |
| Restricted E2B                               | Real create/exec, VM resource, timeout/kill, credential-canary, deny-all network, output and cost measurements; a working Lambda Go adapter and durable cleanup owner                                 | Reuse, subject to the known exceptions and new bridge/runtime tests below      |
| Cloudflare Code Mode / Dynamic Workers       | Official isolated executor, Worker Loader and network configuration documentation; no Lambda account/deployment or measured runtime/bridge security, cancellation, resource, cost or latency evidence | Retain as the alternative if E2B fails the gate; no second provider now        |
| Separate hardened JavaScript runtime/service | No deployed candidate, isolation design or measurements in this repository                                                                                                                            | Defer; building and operating another boundary has no demonstrated benefit yet |

The [E2B spike](../research/agent-harness-e2b-spike.md) measured cold create-to-first-exec
p50 383 ms / p95 1222 ms (N=12), warm exec p50 100 ms / p95 113 ms (N=120), and list-price
cost $0.00003025 per sandbox-second for 2 vCPU / 512 MiB. These are one-location sandbox
measurements, **not Code Mode performance or cost results**. The stdin round trips and tool
work may dominate a composition task; AH4.4 must measure the full path.

Cloudflare's [official executor API](https://developers.cloudflare.com/agents/tools/codemode/api-reference/)
and [example](https://developers.cloudflare.com/dynamic-workers/examples/codemode/) document
`DynamicWorkerExecutor` and a Worker Loader binding. Its
[outbound policy](https://developers.cloudflare.com/workers/runtime-apis/bindings/worker-loader/#globaloutbound)
can block global network access with `globalOutbound: null`. Current retrieved docs disagree
on the default timeout (30 versus 60 seconds); any future spike must pin package/source and
set a timeout explicitly. Documentation is a candidate capability, not measured acceptance.
These primary docs were checked through Context7 on 2026-12-09; no Cloudflare service was used.

## Runtime and transport contract for the first slice

1. Expose one `codemode` tool accepting a bounded JavaScript async function body. Its narrow
   API provides authorized discovery, schema lookup and invocation. Use the existing registry
   and dispatcher limits rather than introducing a separate catalog or policy engine.
   JavaScript syntax accepted by the pinned guest runtime is the supported language; no
   TypeScript annotations, JSX, package installation or import resolution contract. Syntax
   errors produce explicit failure; language restrictions do not provide isolation.
2. Pin and verify the guest JavaScript runtime version and bootstrap digest in the executor
   configuration before accepting a run. The existing `base` template ID and envd pin are
   in ADR 0015; they do not establish a Node/runtime version. Runtime availability/version
   and bootstrap execution are still unmeasured and must be recorded before selection is
   accepted. Do not download packages at execution time.
3. Keep ADR 0015's deny-all egress, disabled public inbound and disabled localhost exposure.
   The host reads bounded framed requests from process stdout and sends bounded responses
   through stdin over the authenticated envd connection. No guest-to-Lambda HTTP connection,
   public callback port, DNS allowance or outbound exception is needed.
4. The pinned [envd process protocol](../../apps/api/internal/sandbox/e2b/proto/process/process.proto)
   already defines `Start.stdin`, `SendInput`, `StreamInput` and `CloseStdin`; the
   [official E2B streaming guide](https://docs.e2b.dev/commands/streaming) documents stdin
   streaming. The current [Go adapter](../../apps/api/internal/sandbox/e2b/exec.go) starts with
   stdin disabled and exposes bounded output only. Add the minimum bidirectional operation
   through the sandbox owner when implementing; never bypass allocation/lifecycle ownership.
   Protocol availability does not prove this bridge implemented or tested.
5. Treat stdout, stderr, frame IDs, lengths, payloads and claimed terminal results as hostile.
   Bound bytes before buffering/decoding; reject malformed, duplicate, oversized or excessive
   messages. Account for all transcript bytes, logs and responses across both directions.
   Dispatch serially initially; no independent nested-call budget or unbounded pending queue.
6. Bind a short-lived revocable capability server-side to the canonical User, Project Workspace,
   Chat, run, generation/configuration, allocation/sandbox, Code Mode invocation and allowed
   operations. A message cannot choose those identities. Guest-visible material is compromised
   by definition; never include provider, database, WorkOS, R2 or connector credentials.
   Reauthorize discovery/schema reads and every nested invocation, and recheck before result
   release. The framing channel is not an authorization boundary.
7. Nested invokes enter `agent.Service.DispatchTool` with committed logical invocation/call
   identities and canonical argument digests. Existing direct-tool dispatch remains supported.
   No recursive Code Mode, arbitrary HTTP/SQL/host filesystem tools or external writes.
   Capability revocation ends admission on cancellation, supersession, timeout, terminal state
   or policy change. AH4.2 owns implementation and adversarial proof of this boundary.
8. Host time/output/fan-out enforcement must survive a guest replacing the wrapper or spawning
   descendants. On cancellation, timeout, cap/protocol failure or uncertain execution, revoke
   the bridge and destroy the sandbox through its owner; killing only the interpreter or
   closing envd is insufficient. Normal completion also tears down the Code Mode sandbox
   before returning success so malicious descendants cannot survive. The existing one-allocation-
   per-run rule means this first version permits one Code Mode execution per run and does not
   combine it with another general sandbox session. Repeated execution needs a separately
   reviewed allocation/lifecycle change, not silent sandbox reuse or weakened cleanup.

Do not promise a language-level filesystem ban inside the VM. Approved inputs and generated
data there are readable by hostile code. Artifact publication remains exclusively the
authorized host-pull path from AH3; guest paths or claimed artifact references confer no rights.

## Acceptance and activation gates

| Gate                              | Required evidence / owner                                                                                                                                                                                                                                             |
| --------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| AH3 dependency                    | AH3.4 actual-profile results accepted, including credential canaries, private/metadata/DNS/redirect behavior, runaway/output handling and forbidden artifact reads; link the final report here                                                                        |
| Explicit residual-risk acceptance | Backend/security owner extends ADR 0015's metadata exception, VM-wide CPU/memory and wall-time bounds, absent independent CPU-time/process/storage quotas, US processing/data classes and vendor-contract risk to Code Mode; AH3-only acceptance does not grant this  |
| Runtime/deployment pin            | Verify guest runtime version, bootstrap hash, supported syntax/errors and template/config pin on actual E2B; exercise the real stdin/stdout transport                                                                                                                 |
| Bounded policy                    | Record exact code/frame/transcript/result/call/concurrency/deadline limits within existing parent budgets; test partial frames, floods, forged IDs/results, recursive discovery, call exhaustion, revocation, stale generation, cross-User and cross-sandbox attempts |
| Actual isolation                  | Authorized live tests prove credential absence, unchanged deny-all policy, metadata canary, infinite loops, memory/process/output abuse, cancellation and descendant cleanup on the final runtime/bridge configuration; mock-only results cannot pass                 |
| Outcome correctness               | Success/failure/cancel fixtures, persisted logical nested-call identity and output validation; unknown transport/commit/cleanup outcomes stay explicitly incomplete; no snapshots, detached work or durable replay claims                                             |
| Evaluation and spend              | Separate finite authorization for any live Code Mode tests; AH4.4 paired direct/composition results and accepted success/latency/cost thresholds before benefit or MVP-readiness claims                                                                               |
| Owner decision                    | Backend/security owner records accepted scope and residual risks here or in linked issue evidence before #100 implementation; feature activation still requires the actual-runtime gates above                                                                        |

If stdin transport cannot remain bounded, runtime pinning cannot be verified, or the owner
does not accept E2B's remaining isolation limits for Code Mode, keep Code Mode disabled and
run a separately authorized Cloudflare spike. Do not relax deny-all egress to make the bridge
work. Direct tools remain usable but do not close the Code Mode milestone.

## Change scope and evidence boundary

Later implementation reaches the agent tool registry/loop and trusted dispatcher, sandbox
provider/adapter and lifecycle, executor bootstrap/configuration, and feature-local parser,
policy, lifecycle and authorized live tests. Update the Go placement guide when introducing
the executor seam. No new public HTTP contract, database table, dependency, transpiler or
export is justified by this decision alone; add only what implementation evidence requires.

This decision record changes no production behavior and grants no new spend. No executor,
bridge, live test, deployment or benchmark was run while preparing it. Existing E2B results
and current primary documentation support the recommendation; the missing Code Mode evidence
is listed explicitly above. AH4.1 remains open.

## AH4 implementation acceptance and evidence

The original proposal above is preserved as the pre-implementation decision. The owner
acceptance at the top supersedes its pending-acceptance wording only for the stated scope.
The implementation uses the measured guest Node `v20.9.0`, a bootstrap embedded in the Go
binary and a host-driven, bounded envd stdin/stdout channel. No downloads or second executor.
Both runtime mismatch and incomplete/invalid protocol fail closed. The bootstrap hash is
reported by the live suite; changing runtime/bootstrap semantics requires a new tool version.

The internal native mock catalog is the initial permitted nested tool set. No live connector
or inference-provider disclosure is added by this decision. One Code Mode admission per run,
including failed/unknown admissions; three nested calls share the existing four-execution
parent budget. Tool discovery, schema and invoke messages are serial with twelve total frames.
Code is limited to 4 KiB, arguments to 8 KiB, frames to 16 KiB, combined transcript to 64 KiB,
selected JSON result to 8 KiB and wall time to fifteen seconds within the parent deadline.
Whole-VM destruction must succeed before tool success commits. Direct native calls remain
available. Default production wiring does not call `SetCodeSandbox`.

AH4.4 quality/efficiency thresholds and latency/cost tradeoffs remain unaccepted. Nine paired
deterministic controls are scoped executor evidence, not a model-quality evaluation or proof
of the proposed 30% call reduction / 5-point success-regression targets.
