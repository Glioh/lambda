# AH2 owner acceptance packet

- Research date: 2026-12-09
- Scope: proposal only for AH2.1–AH2.4. No AH2 code, service activation, credential access, or live connector call was performed.

## Local implementation acceptance

On 2026-12-09, the repository owner accepted this reviewed packet for local AH2
implementation: versioned registry/discovery, shared trusted dispatcher and GitHub MCP
read support restricted to `Glioh/lambda`. This extends ADR 0011's local capability policy
through AH2. The initial resources are issue 82 without comments and `README.md` at the
pinned revision identified below. Historical pending-acceptance text below is superseded
only for local implementation and deterministic fixture tests.

Live smoke remains explicitly deferred. No credentials may be used and no real connector
call may run until the repository-limited read-only credential, exact server digest and
dated $0 smoke manifest are verified and authorized. Provider disclosure, paid calls,
external writes, executors and Vevo remain outside this acceptance.

- State observed: branch `docs/agent-harness-roadmap` at `b750356`; AH1.4 (#91) was still a dependency in progress. Confirm the current branch head and AH1.4 evidence before implementation.

## Accepted AH1 boundary

Orchestrator review on 2026-12-09: AH1.4 is integrated at `ee4fdf5` after final fixes
`3c9cf10`. Required checks, generated API/client tests, full PostgreSQL-backed Go tests
and Linux race tests for agent, Chat and HTTP passed. AH2 remains a separate acceptance
checkpoint. Lambda uses Go 1.27.4, meeting the proposed SDK's Go 1.26 minimum; no toolchain
upgrade is needed. The SDK license transition and GitHub server release were independently
confirmed from pinned primary source.

The proposed first smoke reads only issue 82 metadata/body (no comments) and `README.md`
at Lambda revision `ee4fdf5a0191805edbcc37a1fb17a536537f6e1b`. Output stays in the trusted
local harness with no model/provider invocation. Later disclosure to a model provider is a
separate data-policy gate. Local AH2 implementation approval is separate from live-smoke
authorization; the live test stays blocked until credential scope, binary/image digest
and a dated test manifest are verified.

ADR 0011–0014 are accepted for internal mock-only AH1. That acceptance covers one Lambda-owned dispatcher as the future policy boundary, canonical User/run scope, deny-by-default external writes, bounded results and redacted audit intent, mock-only rollout, and a $0 live-spend ceiling. It does not accept a real service, remote data disclosure, credential, MCP server, live test, or AH2 policy choices. The implemented `agent.Execute` still advertises only `mock.v1.read` against fixed run-scoped mock data. Keep that path and owner; do not imply AH2 behavior already exists.

## Proposed smallest AH2 connector

Use **GitHub’s official MCP server as a locally launched stdio process**, pinned to release `v2.3.0` / commit `c6b629f`. It is MIT-licensed. Provide a GitHub fine-grained token restricted by GitHub itself to repository `Glioh/lambda`, with read-only Contents and Issues permissions; inject it only as `GITHUB_PERSONAL_ACCESS_TOKEN` into the trusted server process. Never put it in model context, run/sandbox environment, arguments, persisted invocation data, or logs. Pin the executable/container digest as well as the source release before a live test.

The server documents `--read-only` and `--tools` selection. Proposed exposed tool names are only `issue_read` and `get_file_contents`; verify the pinned release's actual advertised catalog at startup and fail closed on any difference. Fix the target repository to `Glioh/lambda` in trusted dispatcher policy, reject model-supplied owner/repository values that differ, and pass only the requested issue number or repository-relative path. A fixed local process avoids accepting a model-provided URL and keeps the token in the trusted host.

**Boundary limitation:** GitHub enforces the token's repository and permission boundary. Server read-only/tool filters reduce available calls but are configuration, not an independent tenant boundary; the Lambda host must still enforce the tool allowlist and exact repository/path checks on every call. Do not claim server-side row or path confinement. If GitHub cannot issue a token genuinely limited to this one repository with read-only Contents and Issues access, do not run the live connector. A dispatcher allowlist cannot compensate for a broadly scoped credential.

This target discloses selected issue or file content from `Glioh/lambda` to the model provider as tool output. Require explicit user-visible disclosure before each live smoke run, permit only a User who is authorized for this integration, and reject secrets, credentials, private user data, and unrelated repository content from being sent. Treat returned text as untrusted data; injection in an issue or file cannot change tool, repository, or destination policy. Do not include issue comments in this first target unless the owner explicitly expands the disclosed data class and exact tool allowlist.

### Proposed initial hard limits

These are review values, not established SDK or GitHub limits.

| Boundary                        |                                                                                                                                                         Proposed limit |
| ------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------: |
| Configured servers / transports |                                                                                                          One fixed local stdio server; no URL field or remote fallback |
| Catalog                         | At most 2 exact tool names; 16 KiB total advertised metadata; 8 KiB per JSON schema; depth 8; reject unknown tools, duplicate names, invalid schemas, or larger values |
| Discovery                       |                                                                                            Page size at most 10; at most 2 pages / 20 returned records per logical run |
| Invocation                      |                                                      10 s per call, 30 s total connector time per run; cancellation closes the MCP session and kills the child process |
| Inputs                          |                 At most 8 KiB JSON arguments; issue number positive and repository fixed; path must be relative, normalized, and within the GitHub repository API path |
| Outputs                         |                                                         At most 64 KiB raw result per call and 128 KiB total per run; reject oversize results, never decision-truncate |
| Fan-out / retry                 |                                                                                           Serial calls, at most 4 calls per run, no automatic retry for tool execution |
| Live smoke                      |            One named authorized User, one run, at most 2 calls (repository issue metadata + one issue or file read), 30 s total, $0 spend, no paid provider or sandbox |

Use HTTP only if a later owner decision selects a named remote endpoint. The official Go SDK’s Streamable HTTP client accepts a configured endpoint and supports request cancellation and bounded SSE event size; it does not make an arbitrary endpoint safe. A remote transport would add server identity, OAuth, redirect/DNS and egress controls, so it is not the first target.

## Official Go SDK evidence

The maintained official SDK is [`github.com/modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk), release [`v1.9.1`](https://github.com/modelcontextprotocol/go-sdk/releases/tag/v1.9.1) (published 2026-12-07; commit `028bb33f610e482a2effb03dc6e7cc5584638fc1`). Its `go.mod` declares Go 1.26.0. The project is in a license transition: repository metadata reports no SPDX assertion; its LICENSE says new code/spec contributions are Apache-2.0 while contributions without relicensing consent remain under their original MIT terms. Recheck dependency and transitive licenses before adding it.

The official package docs expose stdio and Streamable HTTP client transports. `StreamableClientTransport` takes an explicit endpoint and HTTP client; it offers OAuth handler support, reconnect configuration and a configurable maximum SSE event size. The SDK documents context cancellation of tool calls. Set Lambda deadlines explicitly; the SDK is protocol plumbing, not the policy/timeout/output enforcement layer. The SDK does not turn model-discovered URLs into trusted endpoints. Lambda declares Go 1.27.4, meeting this Go 1.26 minimum without an upgrade; SDK version and license adoption remain part of the AH2 decision.

Sources: [official Go SDK releases](https://github.com/modelcontextprotocol/go-sdk/releases), [SDK go.mod](https://github.com/modelcontextprotocol/go-sdk/blob/028bb33f610e482a2effb03dc6e7cc5584638fc1/go.mod), [SDK LICENSE](https://github.com/modelcontextprotocol/go-sdk/blob/028bb33f610e482a2effb03dc6e7cc5584638fc1/LICENSE), [official package docs: stdio client](https://pkg.go.dev/github.com/modelcontextprotocol/go-sdk/mcp#CommandTransport), [official package docs: Streamable HTTP](https://pkg.go.dev/github.com/modelcontextprotocol/go-sdk/mcp#StreamableClientTransport), [official package docs: cancellation example](https://pkg.go.dev/github.com/modelcontextprotocol/go-sdk/mcp#example-Session-CallTool-cancellation), [GitHub MCP Server v2.3.0](https://github.com/github/github-mcp-server/tree/v2.3.0), [server configuration](https://github.com/github/github-mcp-server/blob/v2.3.0/docs/server-configuration.md), [remote server configuration](https://github.com/github/github-mcp-server/blob/v2.3.0/docs/remote-server.md), [GitHub fine-grained PAT permissions](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens#fine-grained-personal-access-tokens).

## AH2 implementation proposal through the existing agent owner

1. **AH2.1 / #92:** Extend `apps/api/internal/agent` registry/discovery within the current owner. Register versioned tool identity, schema digest, backend, capability/effect, retry class, timeout and byte/page caps. Scope discovery to the authorized User/run and paginate bounded metadata. Unauthorized tools are absent, not merely hidden in UI. Keep the two mock registry entries/fixtures needed for conformance; do not introduce a generic registry service or HTTP discovery route unless an existing caller requires it.
2. **AH2.2 / #93:** Route native mock and MCP calls through the same Lambda-owned validation/authorization/budget boundary before execution and after return. Derive User, Chat, run and generation from trusted run state, never arguments. Check repository/path destination and effect per call; use stable execution ID plus canonical argument digest; redact audit fields and recheck revocation/supersession. Keep side effects outside DB transactions and preserve result-before-dispatch persistence. No external-write tool or approval flow.
3. **AH2.3 / #94:** Add a small connector adapter only after target approval. Configure the one pinned local stdio executable and secret env name in trusted runtime configuration. Enforce tool/catalog/schema/process/time/output bounds outside the model. Use the official SDK only if Go 1.26 compatibility, license review and its transport fit are accepted; otherwise stop and resolve toolchain/SDK fit rather than hand-building MCP. Keep a deterministic local fixture server for transport conformance plus a separate explicitly approved real smoke test.
4. **AH2.4 / #95:** Share the same negative fixtures between mock/native and MCP dispatch. The local fixture proves contract behavior only; only the approved GitHub smoke test can satisfy the real-connector gate. Preserve existing Chat, Credit, SSE and AH1 run behavior.

The AH2 extension of ADR 0011 should accept exact read disclosure class and destination (`Glioh/lambda` issues and selected repository files), named token permissions and custody, server/version identity, host-enforced tool/resource allowlist, audit/retention fields, numerical limits above, explicit denial cases and residual risk that remote content reaches the model provider. It should keep writes and sensitive/irreversible effects prohibited. ADRs 0012/0013 extend only with the smoke-test evidence rubric and explicit $0 authorization; neither is blanket live-service or paid-operation permission. ADR 0014 remains the model-call contract; MCP tool schemas/results are validated by the dispatcher.

## Shared negative security fixtures

Run each applicable case against native and MCP entry points and assert **zero connector calls** for denial cases, no leaked secret/full payload in audit output, and a bounded terminal result:

- Cross-User/run/Chat spoofing; model-supplied repository other than `Glioh/lambda`; path traversal, absolute path, encoded traversal, or unexpected ref.
- Unauthorized discovery; unknown or duplicate tool; tool/schema version drift; malicious description/schema; schema depth/size overflow; malformed or additional input fields.
- Revoked capability, cancelled/superseded/terminal run, stale generation, expiry, and replayed execution ID with a different argument digest.
- Returned prompt injection asking for a token, another repository, or a URL; assert it remains data and does not widen the next call.
- Token sentinel absent from model prompt, process arguments, outputs, audit logs and stored invocation. Verify a deliberately over-scoped token is rejected in preflight; never test by printing its value.
- Redirect/destination change, unsupported endpoint or URL in tool data, fake server identity, unexpected advertised tool, and subprocess exit/restart.
- Invalid output, oversized single result, oversized aggregate, too many pages/calls, slow/hung process, cancellation and cleanup; assert explicit denial/limit outcome with bounded bytes/time and no retry.
- Read-only invariants: no issue/comment/repository writes, no arbitrary HTTP, no external side effects. Attempted write tool must be undiscoverable and denied at dispatch.

## Owner decision required before implementation/live test

Approve or reject each field; blank means blocked:

- Named Go owner and security reviewer; accepted AH1.4 commit/evidence and AH2 dependency order.
- Connector: official GitHub MCP server local stdio, release `v2.3.0`, exact pinned binary/image digest; whether the two proposed tools and issue/file content disclosure are acceptable.
- Exact allowed resource: `Glioh/lambda`, refs/path policy, issue-number policy, and User eligibility. Confirm GitHub can issue a genuinely repository-limited token with only read Contents and Issues permissions.
- Named credential custodian and storage/injection mechanism. Environment variable name only: `GITHUB_PERSONAL_ACCESS_TOKEN`; no value in this packet. Confirm revocation owner and cleanup date.
- Approving product/data owner for disclosure of selected private repository data to the configured model provider, with user-visible notice/consent behavior.
- Accept or edit the numeric limits table; define redacted audit fields/retention and evidence destination.
- Smoke manifest: named User, exact issue/file, maximum 2 tool calls/1 run/30 seconds, start/end window and stop contact; confirm $0 total and per-run ceiling, no paid provider/sandbox, and no implicit use of existing credentials.
- Confirm all write and sensitive/irreversible tools remain disabled, and who accepts the residual risk / kill switch.

After implementation and static/local fixture review, require this approval record before starting the real smoke. On completion, revoke/delete the test credential, terminate the local server, remove temporary process/config material, confirm revocation and record only redacted outcome evidence. A local fixture alone does not satisfy AH2 exit.

## Status and evidence boundary

Issues [#92](https://github.com/Glioh/lambda/issues/92)–[#95](https://github.com/Glioh/lambda/issues/95) remain blocked pending AH1.4 and owner gates; this note is a research proposal, not an implementation or issue-state change. No credentials were read, no service authentication or API calls were made, no MCP server was launched, no paid service was used, and no smoke test ran. The GitHub MCP facts above are based on official public source/docs and release metadata checked on the research date; maintainers may change releases or hosted behavior.
