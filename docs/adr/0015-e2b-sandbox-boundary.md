# ADR 0015: E2B Sandbox Boundary (AH-ADR3)

- Status: **Accepted** for AH3 by the repository owner on 2026-12-09 (see "Owner acceptance"); owner reported adversarial-test permission received in the AH3.4 session
- Date: 2026-12-09
- Related: PRD §§7.3, 8, 11.1, 15; ADRs 0009, 0011, 0013; issues #87, #96–#99
- Evidence: [E2B feasibility spike](../research/agent-harness-e2b-spike.md); raw results under `docs/research/raw/e2b-spike-2026-12-09/`

This proposes a restricted E2B profile and integration shape for AH3 from one live spike (E2B
JS SDK 2.67.1, template `base`, 2 vCPU / 512 MiB, one account, one client location). It grants no
spend, no executor selection for Code Mode (AH-ADR2 is separate), and enables nothing. Cloudflare
and other executors were **not run: no account/access**.

## Decision summary

1. **Proceed with E2B for `sandbox_local` compute in AH3 only with network egress fully denied.**
   Do not offer general Internet, package-registry or domain-allow-list egress through E2B in AH3.
2. **Recommend against** relying on E2B for these capabilities, because the spike measured them as
   failing the controls in ADR 0011: blocking the metadata address, single-domain egress
   allow-lists, and DNS exfiltration resistance when any domain is allowed. Egress beyond deny-all
   needs a Lambda-owned egress proxy (outside E2B) or a vendor fix, then a fresh test.
3. **Integrate from Go through a narrow adapter over the published REST API plus the envd
   Connect protocol**, pinned to an OpenAPI/proto commit and guarded by an opt-in live smoke test.
   No official Go SDK exists.
4. **Lambda owns cleanup.** E2B's per-sandbox timeout is the backstop, never the plan.
5. **Pause, snapshot and live-process resume stay unavailable.**

## Restricted E2B profile (proposal)

| Setting     | Value                                                                                                                                                              | Evidence / reason                                                                                                         |
| ----------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------- |
| Template    | `base` (pinned by ID `rki5dems9wqfm4r03t7g`, envd 0.12.1) for the first slice; later a Lambda-built, versioned template recorded in the allocation row             | default only was measured; custom templates are unmeasured                                                                |
| Resources   | `cpuCount: 2`, `memoryMB: 512` (the template default); raise only after measurement                                                                                | create reports and guest observe the same values; OOM-kill at the VM boundary                                             |
| Network     | `denyOut: ["0.0.0.0/0"]` (SDK `ALL_TRAFFIC`) **and** `allowPublicTraffic: false` **and** `exposeLocalhostPorts: false`; **no `allowOut`**; `dnsServers` irrelevant | deny-all blocked public, private and DNS; defaults expose guest ports publicly even for loopback-only services (HTTP 200) |
| Timeout     | per run: `min(remaining run wall budget, 300 s)` at create, `lifecycle.onTimeout: kill`, `autoResume` off; never extended without a new owner check                | timeout killed within 81 ms of `endAt`                                                                                    |
| Metadata    | tag every sandbox `lambda_run_id`, `lambda_user_id` (opaque IDs), `lambda_env` for sweeps and audit; no secrets, no prompt text                                    | list API filters by metadata                                                                                              |
| Environment | pass **no** secrets or reusable credentials in `envs`; only run-scoped, non-secret parameters                                                                      | host-only canary never appeared in env/files/processes (user and root)                                                    |
| Guest user  | assume the guest is fully attacker-controlled including root (`sudo` is passwordless)                                                                              | guest `ulimit`/permissions are not boundaries                                                                             |
| Concurrency | cap per User and globally in Lambda; account limit is 10 on Hobby                                                                                                  | pricing page                                                                                                              |

AH3 must **not** use: `/unstable/*` or `/admin/*` operations, volumes, IAM tokens, egress proxy transforms,
MCP-in-sandbox, public sandbox URLs, or `allowOut` with domains.

### Egress controls that did not meet the threat model

| ADR 0011 control                                          | Result                                                                                                        | Consequence                                                                                                                                                                                                                                                                                                             |
| --------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Reject metadata addresses                                 | **measured-fail**: `169.254.169.254` reachable under deny-all and under `denyOut:["169.254.0.0/16"]`          | The service is the microVM's own Firecracker MMDS (token-gated; showed only `accessTokenHash`, `address`, `envID`, `instanceID`). Not a provider-credential store. **Needs explicit security acceptance**, a vendor statement that MMDS never holds secrets, and a periodic canary test. Never rely on it being blocked |
| Reject non-approved destinations with a domain allow-list | **measured-fail**: allowed `Host`/SNI sent to a different IP reached it (HTTP 200)                            | No domain allow-lists                                                                                                                                                                                                                                                                                                   |
| DNS exfiltration                                          | **measured-fail only when a domain is allowed** (8.8.8.8 fully open); deny-all and `dnsServers: []` closed it | If a domain list is ever used, `dnsServers: []` is mandatory (then name resolution requires host-pinned `/etc/hosts`)                                                                                                                                                                                                   |
| Redirect escape                                           | measured-pass                                                                                                 | n/a under deny-all                                                                                                                                                                                                                                                                                                      |
| IPv6                                                      | **not-run (no route)**                                                                                        | Re-test if E2B enables IPv6                                                                                                                                                                                                                                                                                             |

## Go integration route

- Adapter in `apps/api/internal/` (final package decided by the Go lead and `apps/api/ARCHITECTURE.md` when AH3.1 starts) with a Lambda-owned interface: `Create`, `Exec`, `WriteFile`, `ReadFile`, `Signal`, `Inspect`, `Destroy`, `List`. Nothing in the interface exposes E2B types.
- Control plane: `POST /v2/sandboxes` (`X-API-Key`), `GET/DELETE /sandboxes/{id}`, `GET /v2/sandboxes`. Data plane: `process.Process/Start` (Connect streaming JSON, 5-byte envelopes) and `SendSignal`; `filesystem` Connect or envd REST `/files` for transfers; auth is the per-sandbox `X-Access-Token` from create.
- Pin `e2b-dev/E2B` `2a6afdcb96a522c57da8598f0e564f348af7cf79` and `e2b-dev/infra` `df1dc61a34ef99a4f65f4e3dbb319dba0860388b`. Prefer generating a Connect client from the pinned protos (buf + connect-go) over hand-rolled framing; the stdlib probe at `docs/research/spikes/e2b/goprobe` proves the wire protocol, not the final structure. Any new Go dependency needs the Go lead's review.
- Byte caps are enforced in the Go stream reader (the probe kept exactly the cap and killed in 88 ms). Never use a vendor SDK stream that buffers unbounded output. Treat frames as untrusted: bound frame size and per-run total.
- Contract guard: recorded REST/Connect fixtures from the pinned commit, a fixture-vs-spec drift check, and the opt-in live smoke test (create → exec → cap → kill → verify gone), run by an operator within an approved budget, as the compatibility gate. The vendor ships weekly; plan for adapter maintenance.
- Credentials: `E2B_API_KEY` stays in the trusted Go config/secret store; the per-sandbox access token is held in memory only, never logged, never returned to the web client or model, and discarded at destroy.

## Lifecycle, teardown and orphan guarantees

Measured: timeout enforcement (+81 ms), kill ≈106–130 ms, killed IDs not reconnectable, a crashed client's sandbox still died at its timeout, `disconnect()`/`AbortSignal` do not stop server-side work (a client-side timeout did), `Signal` kill stopped a process in ≤105 ms.

- **Cleanup owner: the Lambda Go backend** (run-lifecycle owner per ADR 0009), not E2B and not the web.
- Before `Create`, persist an allocation row (run, User, intended timeout/expiry, template version, status `allocating`, idempotency/metadata tags). After create, record `sandboxId`. Create with `Idempotency-Key` where available so an unknown create outcome can be reconciled by listing with the `lambda_run_id` tag.
- Destroy on cancellation, terminal state, expiry and shutdown; record `destroyed` only after `DELETE` returns 204/404 or `getInfo` reports not found. A failed destroy leaves the row `cleanup_pending` and is retried by a Lambda-owned sweeper (no queue dependency, per #98), with an operational alert past a threshold.
- Sweeper also lists E2B sandboxes by tag and destroys any that Lambda has no live allocation for (covers a crash between create and persist).
- Disconnect/cancel semantics: request cancellation must call `Signal` and then `Destroy`; never rely on closing the stream. MVP is request-owned: disconnect cancels the run.
- Sandbox loss (timeout, kill, host fault) is an explicit `incomplete`/`sandbox_lost` outcome; the run may restart only from committed inputs and the versioned template.
- Leak ceiling: a crashed Lambda leaks at most `timeout` seconds of one sandbox's cost (≈$0.009 for 300 s at list price).

## Artifact transfer path

- Inputs: the host writes approved bytes into the sandbox through the adapter (`WriteFile`). The sandbox never receives R2 or database credentials, signed URLs for Lambda storage, or arbitrary fetch capability.
- Outputs: the host **pulls** declared paths through the adapter (never the sandbox pushing out). Before reading, `getInfo`/stat each path and refuse symlinks, directories and non-regular files; resolve and confine under an approved root on the host side. envd enforces only the guest user's permissions; `..` is normalized and symlinks are exposed, so confinement is Lambda's job.
- The Go reader enforces a hard byte cap and file-count/total-size caps while streaming (stop at the cap and report `too_large`, do not truncate silently); computes SHA-256 as it streams; validates declared type by content sniffing; rejects archives by default (archive bomb handling is a separate AH3.2 decision).
- Persist to R2 through the accepted storage owner with an opaque server key, then commit authoritative metadata (User/run, size, checksum, status) in one durable step; a sandbox file or an uploaded object alone is not success. Delete the R2 object on failed commit; keep objects unreadable until commit.
- Measured: 100 MiB transferred with matching SHA-256 (≈3–4 MiB/s from the test client; transfers were buffered by the JS SDK). No server-side cap was seen below the disk size (≈21 GB free): the per-artifact cap must be Lambda's and small (proposal: tens of MiB, to be set by the AH3.2 owner).

## Pause, snapshot and replay limits

- One measured full-memory pause/resume preserved a live process (pid alive, counter continuing) and a snapshot was created and deleted. This shows the capability exists, **not** that Lambda may promise it: no test of long pauses, retention, open connections, secrets in snapshot memory or paused-storage cost.
- AH3 does **not** use pause, autoPause, `createSnapshot`, `fork` or auto-resume. Timeout action is `kill`. Recovery is only "recreate from committed inputs and the pinned template" with an explicit incomplete outcome when impossible. Live-process resume stays unavailable per PRD §8.1 until separately proven, including a canary scan of snapshot contents.

## AH3 acceptance criteria: evidence status

| AH3 criterion                                                                                       | Supported by evidence                                                                                                    | Remains unproven                                                                                                                                                                           |
| --------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| #96 lazy create/execute/inspect/stop/destroy tied to run/User, pinned template, no cross-User reuse | Create/exec/signal/destroy work from Go; metadata tagging available                                                      | Lambda ownership tests, cross-User reuse (one sandbox per run is the plan), failure injection (create failure, exec timeout, destroy failure)                                              |
| #96 resource/network/port/time/storage/process/file/output/egress caps enforced at the boundary     | CPU/memory/disk bound at the VM; wall timeout; deny-all egress; `allowPublicTraffic:false` closes inbound; Go output cap | No per-process, CPU-time or storage quota settings; no server-side output cap; metadata reachable; process cap is guest-root-bypassable                                                    |
| #97 transfer validation                                                                             | 100 MiB checksum round trip; symlink metadata visible; client-side cap works                                             | Path/symlink/archive/type validation code; R2 commit and cross-User retrieval (needs storage owner)                                                                                        |
| #98 allocation/expiry/cleanup, orphan cleanup, no false success                                     | Timeout/kill/orphan behavior measured                                                                                    | Persisted records, sweeper, retry/alert, shutdown joins (code)                                                                                                                             |
| #99 real isolation tests (canaries, metadata, DNS/redirect, runaway, forbidden reads, cross-User)   | Canary absence, redirect/DNS/private-range results, runaway outcomes on the real service                                 | Bridge token scope/revocation (no bridge exists), snapshot canary, IPv6, cross-User reuse, repeatability under the final profile and owner-approved vendor consent for adversarial testing |

## Residual risks needing owner/security acceptance

1. **Metadata endpoint reachable under deny-all** (E2B-controlled MMDS). Needs vendor confirmation and explicit acceptance of the exception to ADR 0011.
2. **No egress beyond deny-all** in AH3. Any later domain/package access requires a Lambda-controlled egress proxy or vendor remediation and re-test; domain filters are SNI/Host-only and bypassable by destination IP.
3. **Terms of service** prohibit probing/testing the service with no authorized-testing carve-out; the spike's tests stayed inside our own sandboxes and a fixed destination list. AH3.4 should obtain E2B's written consent before running adversarial suites at scale.
4. **Data residency and retention**: US processing, no region selector, sandbox-data retention/deletion undocumented, no SLA. User data (files) enters a third party; needs a data-class decision and DPA.
5. **Unofficial Go integration** against a fast-moving vendor contract; hand-rolled or generated clients need contract tests and ownership.
6. **Vendor-controlled blast radius**: Hobby limits (10 concurrent, 1-hour sessions); API-key compromise allows creating sandboxes billed to the account; the key must stay in the trusted backend with an account spend cap and alerts (ADR 0013 stage-2 pricing remains separate).
7. **Guest root and no process/CPU quota**: a hostile guest can consume its full VM until timeout. Cost is bounded by timeout × concurrency.
8. **Control-plane degradation under fork bomb** (≈6.5 s unresponsive); the adapter must time out its own calls and then destroy.
9. **Latency** measured from one client location (cold create→first exec p50 383 ms, p95 1222 ms, N=12); production numbers need remeasurement from the deployed region.

## Open questions for the owner

1. Accept (or reject) the metadata-endpoint exception, and will you ask E2B to confirm what MMDS can contain?
2. Is deny-all-only egress acceptable for the first AH3 release, or must AH3 include web/package access (which would need a Lambda egress proxy and a new ADR)?
3. Which data classes may enter E2B given US-only/no-retention-terms (and who signs a DPA)?
4. Will you obtain E2B's written consent for adversarial testing (terms of service) before #99?
5. Which Go client approach is approved: generated Connect client from pinned protos (new dependency) or a small hand-written adapter?
6. Account spend cap and alert owner; operator for the live smoke test and sweeper alerts.
7. Per-artifact and per-run caps (size, file count) and whether archives are allowed.
8. Target deployment region for the backend (affects latency and any residency posture).

## Owner acceptance (2026-12-09)

The repository owner, acting as the Security, Go, storage and product/billing owner for this
repository, accepted this ADR with these answers to the open questions above:

1. **Metadata endpoint:** the reachable Firecracker MMDS is accepted as residual risk. It must never
   be relied on as blocked; AH3 keeps a periodic canary check that it exposes no credentials.
2. **Egress:** deny-all only for AH3. No web, package or domain-allow-list egress; anything more
   needs a Lambda-owned egress proxy and a new ADR.
3. **Data classes:** only files the User explicitly attaches to that agent run, plus outputs the run
   generates. No other Chat history, secrets, credentials or other Users' data enter a sandbox.
4. **Adversarial testing:** initially blocked pending permission. In the AH3.4 session on
   2026-12-09 the owner stated, "I have received permission to run the adversarial tests" and
   instructed completion of AH3. The bounded opt-in suite proceeds under that authorization
   and the existing $10 total ceiling. The permission document itself is not stored in this repo.
5. **Go client:** a Connect client generated from the pinned `e2b-dev/infra@df1dc61` envd protos
   (new dependencies `connectrpc.com/connect` and protobuf, reviewed in AH3.1), behind the
   Lambda-owned interface.
6. **Spend and operations:** the repository owner owns the E2B account cap and alerts; the current
   authorized test ceiling is $10 total. Live smoke runs only under that ceiling with explicit
   owner authorization.
7. **Caps:** until AH3.2 proposes measured values, use the conservative defaults in this ADR's
   artifact section; archives are not extracted inside Lambda.
8. **Region:** no residency commitment; US processing is accepted for the data class above.

## Acceptance scope

Original proposal text, kept for history: acceptance requires the Security owner (egress, metadata, canary and residency risks),
Go lead (adapter shape, dependency, cleanup ownership), storage owner (artifact commit) and
product/billing owner (spend, data classes). No named acceptance was found. Mock or vendor claims do
not satisfy isolation acceptance; every pass above is a measurement of the real service on
2026-12-09 and may change with E2B releases.
