# ADR 0011: Proposed Agent Tool Capabilities and Threat Controls (AH-ADR4)

- Status: Accepted for internal mock-only AH1; live services and later releases remain gated
- Date: 2026-12-09
- Related: PRD §§7–8, 11; proposed ADR 0009; accepted ADRs 0001 and 0004

This is a threat/control proposal. It does not enable a connector, executor, network path,
approval flow or external write.

## Security boundary proposal

Every tool dispatch, whether initiated as a native model tool call, Code Mode bridge RPC,
MCP call or future activity, passes one Lambda-owned trusted dispatcher. That boundary
authenticates the canonical Lambda User and authorizes the User, Project Workspace, Chat,
run, tool version, scope, destination, effect, budget and current policy. The model, sandbox,
tool arguments, connector metadata and retrieved content are untrusted. User IDs, tenant IDs,
destinations and permissions supplied in model text or sandbox code never establish
authority. Discovery must apply the same authorization before exposing a tool name/schema.

The Code Mode process receives only a short-lived bridge capability scoped server-side to
one run, sandbox instance, audience, allowed operation set, and invocation budget. It is
treated as compromised/readable by generated code. Revoke it at run cancellation,
supersession, timeout, terminal state or policy change. Every RPC rechecks current
authorization; possession of a token alone cannot bypass revocation or tenant checks.
Reusable provider, database, R2, WorkOS and connector credentials stay in trusted services.
No arbitrary URL, generic HTTP, host filesystem or SQL tool is available to generated code.

## Proposed effect and destination classification

| Class                       | Examples                                                | MVP proposal                                                                | Required policy check                                                                                                 |
| --------------------------- | ------------------------------------------------------- | --------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------- |
| `read`                      | Search, repository metadata, bounded workspace reads    | Disabled until a specific tool and scope are accepted; then least privilege | Tenant/resource ownership, destination allowlist, disclosure classification and bounded result                        |
| `sandbox_local`             | Compute or file changes inside a disposable run sandbox | Allowed only after actual executor/resource/egress gate; no host path       | Run-bound sandbox identity, byte/path/process/time limits, artifact transfer validation                               |
| `external_write`            | Create/update/send/delete at an external service        | Disabled for MVP; no approval flow grants it in this phase                  | Future action-bound, single-use approval plus fresh authorization, idempotency/reconciliation and accepted AH7 policy |
| `sensitive_or_irreversible` | Financial, identity, destructive or high-impact action  | Disabled                                                                    | Separate future policy and explicit product/security approval; approval alone cannot override a prohibited action     |

Destination policy is independent from effect: read-only access can still disclose sensitive
data. Define per-tool resource scopes, recipient/destination, allowed data class, region where
relevant, and permitted egress. Default Code Mode network to none; general-purpose sandbox
egress is restricted and may allow only explicitly approved destinations. Reject private,
loopback, link-local and metadata addresses, DNS rebinding, redirects escaping policy, and
unapproved ports at the actual executor/egress boundary. Host-side URL checks alone are not
proof of sandbox enforcement. No real integration or egress exception is approved here.

## Threat / control / evidence matrix

| Threat and attack path                                                                                       | Proposed control                                                                                                                                                                       | Required evidence before enabling affected capability                                                                                                          |
| ------------------------------------------------------------------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Prompt injection in web, repository, file or MCP output instructs secret exfiltration or unauthorized action | Treat all retrieved content as data; dispatcher enforces scope/effect/destination independent of model intent; no write-capable bridge in MVP                                          | Versioned adversarial fixtures across direct/MCP/Code Mode return denial; demonstrate no data sent to unauthorized destination                                 |
| Tenant spoofing through model arguments, URLs, Chat/run IDs or artifact references                           | Canonical authenticated User is the source of identity; every resource read/write is ownership checked at dispatcher and owner domain                                                  | Cross-User and cross-Workspace negative tests for discovery, dispatch, event, artifact and result access; actual HTTP authorization test                       |
| Credential theft from sandbox, logs, outputs or snapshots                                                    | Broker credentials in trusted dispatcher; capability is short lived, narrow and revocable; redact logs; no secrets in environment/files/prompts                                        | Canary secret scan of process env, filesystem, stdout/stderr, model/tool output, logs and snapshot contents against actual executor                            |
| Egress bypass via DNS rebinding, redirects, alternate IP forms, proxying or metadata service                 | Default deny; enforce at actual sandbox/bridge egress; destination check on every request; block internal ranges and metadata                                                          | Real executor adversarial DNS/redirect/private/metadata/IPv6/proxy tests, including races and redirects; mock-only tests do not satisfy gate                   |
| Fan-out, output or schema flood exhausts cost/storage/context or hides malicious content                     | Bound discovery pages/schema bytes/depth, request/result bytes, tool calls, concurrency, wall time, model tokens and run budget; reject oversized result rather than silently truncate | Infinite-loop, recursive discovery, huge schema, output flood and fan-out fixtures terminate at each enforced boundary with bounded spend and explicit outcome |
| Artifact path/URL escape, archive bomb, symlink or cross-tenant object access                                | Transfer only through authorized API; opaque server keys; validate path, type, size, decompression, checksum and owner/run binding; signed URLs short and scoped                       | Traversal/symlink/archive/cross-tenant/expired URL tests on actual transfer path; verify deletion and orphan cleanup                                           |
| Stale capability, revoked permission, superseded run or reused approval                                      | Recheck authority on every dispatch; revoke on run lifecycle changes; future approval binds canonical action digest, target, actor, tool version and expiry                            | Replay revoked/expired/modified capability and approval; stale-generation and stale-worker requests denied at enforcement boundary                             |
| Duplicate or uncertain external effect after timeout/crash                                                   | Keep writes disabled; later require stable operation identity, provider idempotency/reconciliation or explicit unknown state; never blind retry                                        | Inject crash before/after remote call and local record; prove no duplicate or report unknown requiring intervention                                            |
| MCP metadata/schema poisoning or server impersonation                                                        | Explicit configured server identity/transport; bounded and versioned metadata; schema is untrusted input; no user-selected arbitrary server URL                                        | Invalid/oversized schema, server swap and spoofed tool name fixtures denied; connector identity/release pinned                                                 |

## Schema, output, retention and approval taxonomy

Validate complete tool arguments against the registered versioned schema at dispatch; reject
partial or malformed calls before effects. Bound schema size/depth, argument bytes, result
bytes, discovery page size, per-call timeout, total run calls and concurrency. A result that
exceeds limits fails explicitly; never silently truncate data used for a decision. User-facing
summaries are distinct from protected audit metadata. Store digests and necessary execution
facts instead of raw sensitive arguments when possible. Define retention and delete content
and event payloads with their Chat/run owner; retain no prompt or artifact content merely for
audit. Exact retention windows and legally required accounting/security fields need owner
decision.

Approval taxonomy proposal for later phases:

1. `none`: allowed read or local action under existing policy; no approval can expand scope.
2. `user_action`: future explicit, single-use, expiring approval for a permitted external
   action, bound to exact action digest/target/tool/version/actor; execution rechecks auth.
3. `prohibited`: policy disallows action regardless of user approval, including MVP external
   writes and sensitive/irreversible operations until separately accepted.

AH0/AH1 have no working approval feature. Do not present a proposed taxonomy as implemented.

## Review gates / unresolved

- **Security owner:** accept threat coverage, capability shape/revocation, egress evidence,
  data retention, approval taxonomy and explicit residual risks. Real executor tests remain
  AH0.3/AH3/AH4 gates.
- **Go lead:** accept shared dispatcher ownership and interaction with auth, `ai`, `storage`,
  `attachment` and proposed `agent` boundaries.
- **Product/billing owner:** accept data disclosure classes and future approval UX; confirm
  prohibited actions and no paid access without AH-ADR6.
- **Web owner:** confirm denial and incomplete outcomes can be shown accurately without
  leaking protected payloads.
- **Vevo counterpart:** clarify only invocation/transport boundary; Vevo is not granted tool
  or application authorization authority.

No named person acceptance or actual-resource evidence was found in issues #82/#84 or the
reviewed source on 2026-12-09. External writes remain disabled; mock evidence cannot close
the real-enforcement gates.

## Acceptance scope

On 2026-12-09, owner acceptance was extended to local AH2 implementation under the
[reviewed AH2 packet](../research/agent-harness-ah2-acceptance.md). Registry/discovery,
shared dispatch and repository-restricted GitHub MCP support may be implemented and
tested with local fixtures. Live smoke, credential use and provider disclosure remain
deferred under that packet's separate gates. External writes stay prohibited.

On 2026-12-09, the repository owner explicitly accepted ADRs 0009–0014 in the
implementation session for internal mock-only AH1, including lifecycle, authorization,
retention, inference and finite mock budgets. This supersedes pending-acceptance language
below only within that scope. Recommendations remain gated for live services, paid tests,
pricing, executor selection and Vevo integration. Historical proposal wording records the
reviewed design; it is not evidence of implemented behavior or real-service conformance.
