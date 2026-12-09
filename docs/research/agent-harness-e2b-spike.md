# E2B feasibility spike (AH0.3, E2B half)

- Date: 2026-12-09
- Issue: #87 (AH0.3), feeding AH3 (#96–#99). Branch base: `docs/agent-harness-roadmap` at `b2e5c44`.
- Status: **measured evidence for ADR 0015 (Proposed)**. This note selects nothing and approves nothing.
- Authorization: repository owner, 2026-12-09, live E2B use on the existing free-trial account, hard ceiling **$10**; ≤3 concurrent sandboxes, each ≤5 min, ≈60 sandbox-minutes, default/smallest template only. Cloudflare and any other executor are **not run: no account/access**.
- Harness, Go probe and raw JSON: [`spikes/e2b/`](spikes/e2b/README.md), [`raw/e2b-spike-2026-12-09/`](raw/e2b-spike-2026-12-09/). All numbers below are from those files.

## Headline results

1. **Go route is feasible** with only the standard library: REST control plane + envd Connect-JSON streaming, with exact byte-cap enforcement and kill. It is unofficial (no E2B Go SDK), partly undocumented and must be pinned and contract-tested.
2. **Deny-all egress blocks the Internet, private ranges and DNS, but the Firecracker metadata service (`169.254.169.254`) stays reachable and cannot be denied** (measured-fail against ADR 0011's "reject metadata addresses at the executor boundary"). Content observed was low-sensitivity (see §5), but the control as written is not met.
3. **A single-host _domain_ allow-list is bypassable.** An allowed `Host`/SNI sent to a non-allowed IP got through (HTTP 200), and `8.8.8.8` is fully open (all ports, so a DNS-exfiltration channel) whenever a domain is allowed. Measured-fail. IP/CIDR allow rules were precise at L3.
4. Lifecycle is good: timeout enforced within 81 ms of `endAt`; kill ≈106 ms; orphan after client crash dies at its timeout; disconnect and `AbortSignal` do **not** cancel server-side work.
5. Resource limits hold the VM boundary (OOM-kill, ENOSPC, vCPU share) without taking down the sandbox or the API, but there is no per-process or output cap; the JS SDK buffers unbounded output.
6. Spend: **≈$0.043** at list price (53 sandboxes, ≈24 sandbox-minutes) against the $10 ceiling. Zero sandboxes remain.

## Method

Node 24.13 harness using the official SDK for measurement; a separate Go 1.27.4 probe for the Go route. Each experiment creates sandboxes through one helper that caps the timeout at 300 s, appends every create/kill to `ledger.jsonl`, and force-kills on exit. The API key was read only from the process environment (loaded from the owner's gitignored `.env`), never printed or passed into a sandbox; stored outputs are scrubbed of the key and of per-sandbox access tokens, and the committed tree was grepped for the key (no match). Network probes touched a fixed list of destinations (no scanning). Latency numbers include the round trip from this development machine to E2B; its location is not controlled, so treat them as upper-bound client-side figures, not Lambda-server figures.

## Pinned versions and licenses

| Item                      | Pin                                                                                                                           | License                            |
| ------------------------- | ----------------------------------------------------------------------------------------------------------------------------- | ---------------------------------- |
| E2B JS SDK (`e2b` on npm) | `2.67.1` (exact; `spikes/e2b/package-lock.json`); source `e2b-dev/E2B` `packages/js-sdk`                                      | MIT (`package.json`)               |
| `e2b-dev/E2B` repo        | `2a6afdcb96a522c57da8598f0e564f348af7cf79` (2026-12-09); OpenAPI `spec/openapi.yml`, envd specs `spec/envd/`                  | Apache-2.0 (repo `LICENSE`)        |
| `e2b-dev/infra` repo      | `df1dc61a34ef99a4f65f4e3dbb319dba0860388b` (2026-12-08); `packages/envd/spec/process/process.proto`, `filesystem.proto`       | Apache-2.0 (repo `LICENSE`)        |
| envd REST spec            | `spec/envd/envd.yaml` v0.1.3; the E2B-repo `process.proto` is byte-identical to the infra one at the pins above               | Apache-2.0                         |
| Template                  | `base` (id `rki5dems9wqfm4r03t7g`), Debian 12, kernel `6.1.190+`, envd `0.12.1`; default user `user` with passwordless `sudo` | n/a                                |
| Go                        | go1.27.4 windows/amd64; stdlib only (`goprobe/go.mod`, no third-party modules)                                                | n/a                                |
| Service terms/privacy     | Read 2026-12-09 from e2b.dev (`/terms`, `/privacy`, `/pricing`, docs `sandbox/internet-access`); living pages, not versioned  | proprietary service terms (see §9) |

## Capability / evidence matrix

Status vocabulary: **measured-pass**, **measured-fail**, **not-supported**, **not-run** (reason given).

| #   | Gate                                                        | Status                                                 | Evidence (details in sections below)                                                                                                                                                                                                                                                                                             |
| --- | ----------------------------------------------------------- | ------------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1   | Supported Go integration surface                            | **measured-pass** (unofficial)                         | §1: REST + envd Connect JSON from stdlib Go; no official Go SDK; endpoints include `/unstable/*`; wire contract is pin-and-test                                                                                                                                                                                                  |
| 2   | Cold create → first exec latency                            | **measured-pass**                                      | p50 383 ms, p95 1222 ms, max 1222 ms (N=12)                                                                                                                                                                                                                                                                                      |
| 3   | Warm exec latency                                           | **measured-pass**                                      | p50 100 ms, p95 113 ms, max 150 ms (N=120)                                                                                                                                                                                                                                                                                       |
| 4   | Hard timeout enforced                                       | **measured-pass**                                      | dead 81 ms after `endAt` (15 s timeout; 0.5 s poll)                                                                                                                                                                                                                                                                              |
| 5   | Explicit kill, unreachable promptly                         | **measured-pass**                                      | kill returns ≈106–131 ms; next exec fails immediately; reconnect → `SandboxNotFoundError`                                                                                                                                                                                                                                        |
| 6   | Cancel a running command                                    | **measured-pass** (via kill/signal only)               | `handle.kill()` → process gone ≤105 ms; client `timeoutMs`/`AbortSignal` do not guarantee server-side stop                                                                                                                                                                                                                       |
| 7   | Client disconnect behavior                                  | **measured** (continues running)                       | background process kept running after `disconnect()`; disconnect ≠ cancel                                                                                                                                                                                                                                                        |
| 8   | Orphan after client crash dies                              | **measured-pass**                                      | SIGKILLed client; sandbox died at 25.049 s for a 25 s timeout                                                                                                                                                                                                                                                                    |
| 9   | Pause / snapshot                                            | **measured-pass (narrow), not relied on**              | full-memory pause kept a live process; one sample only; see §3                                                                                                                                                                                                                                                                   |
| 10  | CPU / memory / disk bound at VM boundary                    | **measured-pass**                                      | OOM-kill at ≈384 MiB, ENOSPC at 21.5 GB, API unaffected; no hard CPU-time cap besides wall timeout                                                                                                                                                                                                                               |
| 11  | Process-count / fork-bomb bound                             | **measured-pass (weak)**                               | per-user `ulimit -u` 1870 (guest-root can change it); sandbox survived, control plane degraded ≈6.5 s                                                                                                                                                                                                                            |
| 12  | Egress deny-all: public Internet                            | **measured-pass**                                      | HTTP/HTTPS blocked (timeouts/resets), both `allowInternetAccess:false` and `denyOut:["0.0.0.0/0"]`                                                                                                                                                                                                                               |
| 13  | Egress deny-all: private RFC1918 / link-local gateway       | **measured-pass**                                      | 10/8, 172.16/12, 192.168/16, 100.64/10 and the gateway `169.254.0.22` unreachable (also unreachable with no policy: no route)                                                                                                                                                                                                    |
| 14  | Egress deny-all: cloud metadata `169.254.169.254`           | **measured-fail**                                      | reachable (HTTP 401 without token) under deny-all and under explicit `denyOut:["169.254.0.0/16"]`; it is the Firecracker MMDS, not AWS/GCP IMDS                                                                                                                                                                                  |
| 15  | Egress deny-all: DNS / DNS exfiltration                     | **measured-pass**                                      | all resolvers incl. 8.8.8.8 blocked, name resolution fails                                                                                                                                                                                                                                                                       |
| 16  | Egress single allowed _domain_: DNS exfiltration            | **measured-fail**                                      | `8.8.8.8` fully open (UDP+TCP); unique-subdomain A/TXT answered. `dnsServers: []` closes it (§5)                                                                                                                                                                                                                                 |
| 17  | Egress single allowed domain: redirect to disallowed host   | **measured-pass**                                      | 302 from httpbin.org → example.com and 301 google.com → www.google.com: second hop blocked                                                                                                                                                                                                                                       |
| 18  | Egress single allowed domain: raw IP vs hostname            | **measured-pass**                                      | raw IP of the allowed host (Host header) blocked; only name-matched traffic passes                                                                                                                                                                                                                                               |
| 19  | Egress single allowed domain: allowed name → non-allowed IP | **measured-fail**                                      | `Host:` = allowed name sent over plain HTTP to non-allowed `104.20.23.154` returned 200/200/301 (portquiz/httpbin/google configs); TLS with allowed SNI to that IP returned 200 (httpbin) and 301 (google) while the same IP with SNI `example.com` was blocked (portquiz case failed at the remote TLS handshake, inconclusive) |
| 20  | Egress single allowed domain: alternative port              | **measured-pass**                                      | TCP connect "succeeds" (proxy accept) but no data on :8080 (reset); raw non-HTTP bytes got 0 bytes back                                                                                                                                                                                                                          |
| 21  | Egress IPv6                                                 | **not-run (no route)**                                 | no IPv6 connectivity even with no policy, so policy enforcement is untestable here; pass-by-absence only                                                                                                                                                                                                                         |
| 22  | Egress IP/CIDR allow (`allowOut:["1.1.1.1"]`)               | **measured-pass (L3-precise)**                         | only that IP, any port/protocol (incl. DNS to it); everything else blocked                                                                                                                                                                                                                                                       |
| 23  | Host credential / canary absent from sandbox                | **measured-pass**                                      | fake host-only canary: 0 hits in env, `/proc/*/environ`, process list, files (user and root); positive control found; no `e2b_`-shaped key strings                                                                                                                                                                               |
| 24  | Canary in snapshots                                         | **not-run**                                            | snapshots were created/deleted without contents inspection                                                                                                                                                                                                                                                                       |
| 25  | Bridge token scope/revocation                               | **not-run**                                            | Lambda bridge does not exist; not an E2B property                                                                                                                                                                                                                                                                                |
| 26  | Output flood bounded by client                              | **measured-pass (Go) / measured-fail (JS SDK)**        | Go probe: exact 65 536-byte cap, SIGKILL in 88 ms; JS SDK buffers 100 MiB and overshoots a callback cap by ≈31 MB                                                                                                                                                                                                                |
| 27  | Command fan-out in one sandbox                              | **measured-pass**                                      | 150 concurrent commands OK in 761 ms; 1500 processes OK; 3000 hit the limit and timed out                                                                                                                                                                                                                                        |
| 28  | File transfer size                                          | **measured-pass**                                      | 1/10/100 MiB with matching SHA-256; ≈3–4 MiB/s from this client; no server-side cap seen                                                                                                                                                                                                                                         |
| 29  | Path / symlink confinement for transfers                    | **not-supported (host must enforce)**                  | envd reads any path the guest user can read, `..` is normalized, symlinks are exposed as metadata                                                                                                                                                                                                                                |
| 30  | Inbound port exposure                                       | **measured-pass only with `allowPublicTraffic:false`** | default: public 200 incl. loopback-only service; `allowPublicTraffic:false` → 403; envd unauthenticated → 401 except `/health`                                                                                                                                                                                                   |
| 31  | Cost per sandbox-second                                     | **measured**                                           | $0.00003025/s for 2 vCPU/512 MiB (§8)                                                                                                                                                                                                                                                                                            |
| 32  | Residency / retention                                       | **not established**                                    | US processing, no region selector, sandbox-data retention undocumented (§9)                                                                                                                                                                                                                                                      |
| 33  | Cloudflare Code Mode / hardened executor                    | **not-run: no account/access**                         | out of scope                                                                                                                                                                                                                                                                                                                     |

## 1. Integration surface and the Go route

### Official SDK and open-source sources

Measurements used `e2b@2.67.1` (MIT). The OpenAPI document at the pinned `E2B` commit declares server `https://api.e2b.app` and `ApiKeyAuth`. The relevant operations used: `POST /v2/sandboxes` (v1 `POST /sandboxes` is `deprecated: true`), `GET /sandboxes/{id}`, `DELETE /sandboxes/{id}` (204), `POST /sandboxes/{id}/pause`, `POST /sandboxes/{id}/connect` (resume), `POST /sandboxes/{id}/timeout`, `PUT /sandboxes/{id}/network`, `GET /v2/sandboxes` (list). The envd Connect services (`process.Process`, `filesystem.Filesystem`) are in the pinned infra `*.proto`; envd REST (`/health`, `/files`) in `envd.yaml`.

### Go probe (`spikes/e2b/goprobe`)

It uses only `net/http`, `encoding/json`, `encoding/binary`. Control plane: `POST https://api.e2b.app/v2/sandboxes` with header `X-API-Key`, body `{"templateID":"base","timeout":<s>,"metadata":{…},"network":{…}}` → HTTP 201 returning `sandboxID`, `envdVersion`, `envdAccessToken`, `domain` (null here), `cpuCount`, `memoryMB`. Data plane: `POST https://49983-<sandboxID>.e2b.app/process.Process/Start` with `Content-Type: application/connect+json`, `Connect-Protocol-Version: 1`, body = one 5-byte Connect envelope (flags byte + big-endian length) wrapping the JSON `StartRequest`. The response is a stream of envelopes carrying `event.start|data|end` (stdout/stderr are base64 `bytes` in JSON); the final envelope has flag bit `0x02` (end-of-stream, possibly an error). Cancellation: `POST /process.Process/SendSignal` with `{"process":{"pid":N},"signal":"SIGNAL_SIGKILL"}` (Connect unary JSON), then abandon the stream. Teardown: `DELETE /sandboxes/{id}` → 204.

**Result: works.** Create 262–277 ms, first exec 183 ms, kill 107–299 ms, `exited:true, exitCode:0`. With `yes … | head -c 104857600` and a 65 536-byte cap: kept exactly 65 536 bytes, `SendSignal` returned in 88 ms, stream abandoned at 372 ms wall (raw: `goprobe-cap.json`). stdout and stderr are separate frames (`goprobe-stderr.json`).

**Header ablation** (envd 0.12.1, `goprobe-omit-*.json`): without `X-Access-Token` → HTTP 401 (`unauthorized access, please provide a valid access token or method signing if supported`); without `Authorization: Basic base64("user:")` → still works (default user `user`); without `E2b-Sandbox-Id`/`E2b-Sandbox-Port` → still works when using the direct `49983-<id>.<domain>` host. So the **minimum is the per-sandbox `X-Access-Token` returned by create**; Basic selects the Linux user. The official SDK additionally routes through `https://sandbox.e2b.app` with `E2b-Sandbox-*` headers.

### What is unstable or undocumented

- No official or community-endorsed Go client. The Connect/JSON data plane is described by proto files, not by documented REST; I hand-framed envelopes. A generated client (buf + connect-go) would be preferable but adds a build-time dependency and was not built here.
- The `49983-<id>.<domain>` host pattern, the `X-Access-Token` header and the `domain` default (null → `e2b.app`) are inferred from the SDK source (`connectionConfig.ts`, `sandbox/index.ts`), not from published API docs. SDK code also uses `sandbox.<domain>` plus `E2b-Sandbox-*` headers as the "stable host" for prod; either may change.
- Paths under `/unstable/…`, `/admin/…` and `/unstable/management/…` are explicitly unstable/internal; Lambda must not use them.
- `GET /sandboxes` is deprecated and returns 400 beyond 5000 matches; use `/v2/sandboxes` pagination.
- API/envd are versioned independently (envd 0.12.1, SDK 2.67.1). The `e2b` npm package was last modified 2026-11-30 per `npm view`, and the readiness note had seen SDK reference `v2.63.0` earlier the same day; E2B changes quickly.

**Go-route verdict: feasible and proven end-to-end for create, exec with streamed output and byte cap, signal-kill and destroy. Recommended only behind a narrow adapter with a pinned OpenAPI/proto commit, recorded response fixtures and the opt-in live smoke test as the compatibility gate.**

## 2. Latency (client = this machine, N shown)

Raw: `exp1-latency.json`. 12 sequential cold sandboxes, each with 10 warm `true` execs, then kill. Template `base`, 2 vCPU / 512 MiB.

| Metric (ms)                  | n   | min | p50 | p95  | max  |
| ---------------------------- | --- | --- | --- | ---- | ---- |
| `Sandbox.create`             | 12  | 228 | 269 | 767  | 767  |
| first exec after create      | 12  | 103 | 112 | 454  | 454  |
| create → first exec complete | 12  | 332 | 383 | 1222 | 1222 |
| warm exec (`true`)           | 120 | 91  | 100 | 113  | 150  |
| kill                         | 12  | 115 | 120 | 131  | 131  |

With N=12 the p95 equals the max; do not read a stable tail from it. Warm exec ≈100 ms is dominated by the round trip to E2B, not by the process.

## 3. Lifecycle

Raw: `exp2-lifecycle.json`.

| Behavior                          | Measurement                                                                                                                                                                 |
| --------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Timeout enforcement               | `timeoutMs` 15 000; `endAt − startedAt` = 15 000 ms; observed not-running 15 081 ms after start (**+81 ms vs `endAt`**, 500 ms poll); later exec → `SandboxNotRunningError` |
| Explicit kill                     | `kill()` resolved in 106 ms; the next exec already failed (≈98 ms attempt); a second kill returns `false`; `getInfo` → `SandboxNotFoundError`; absent from running list     |
| Reconnect to a killed ID          | `Sandbox.connect(id)` → `SandboxNotFoundError: Paused sandbox … not found`. Killed IDs cannot be revived                                                                    |
| Cancel a background command       | `handle.kill()` returned `true`; `sleep` gone ≤105 ms (50 ms poll); 200 ms wall including the poll                                                                          |
| SDK per-command `timeoutMs` (2 s) | client rejects at 2.01 s with `TimeoutError`; no `sleep` survived afterwards                                                                                                |
| `AbortSignal` abort at 1.5 s      | client rejects at 1.51 s; **the `sleep` process kept running** (1 left). Abort is client-side only                                                                          |
| Client disconnect                 | after `handle.disconnect()` a fresh `Sandbox.connect` still saw the process, and the heartbeat file grew 3 → 6 lines; **a dropped client does not stop work**               |
| Orphan after client crash         | child process created a 25 s sandbox and was `SIGKILL`ed 2 s later with no teardown; state stayed `running`; died **25 049 ms** after create (23 040 ms after the crash)    |
| Pause (default `full` memory)     | `pause()` true in 195 ms; state `paused`; `Sandbox.connect` resumed in 313 ms; counter process kept running (3 → 6, same pid alive)                                         |
| `createSnapshot`                  | 627 ms, returned a snapshot ID (`<id>:default`); deleted with `deleteSnapshot`; `listSnapshots` empty at the end                                                            |
| Kill while paused                 | kill succeeded; `getInfo` → not found                                                                                                                                       |

Docs: filesystem-only snapshots drop memory and reboot (processes lost); timeouts can `pause` instead of `kill` (`lifecycle.onTimeout`). I measured one full-memory pause/resume of seconds; I did **not** measure long pause, retention expiry, open network connections across a resume, pause under load, or resume after the 1-hour Hobby session cap. This is evidence the capability exists, not a guarantee Lambda may rely on. ADR 0015 keeps pause/snapshot/live-process resume disabled.

## 4. Resources

Raw: `exp3-resources.json`, `exp6b-processes.json`.

| Item          | Configured                                                                      | Observed                                                         |
| ------------- | ------------------------------------------------------------------------------- | ---------------------------------------------------------------- |
| vCPU          | 2 (`cpuCount`)                                                                  | `nproc` 2                                                        |
| Memory        | 512 MiB                                                                         | `MemTotal` 484 392 kB (≈473 MiB)                                 |
| Disk          | not settable via create API (`diskSizeMB` is read-only; Hobby page says 10 GiB) | rootfs 23.1 GB, 21.5 GB free (**differs from the pricing page**) |
| Process limit | none configured                                                                 | `ulimit -u` 1870, `ulimit -n` 1024; `pid_max` 4 194 304; no swap |

Adversarial runs (each in its own sandbox; control plane and host API probed afterwards):

- **Memory hog** (64 MiB steps, touched): printed up to 384 MiB, then the process was killed (kernel OOM, 5 OOM lines in `dmesg`); sandbox responsive in 160 ms; `GET /sandboxes/{id}` 95 ms, state `running`.
- **Fork bomb** (`:(){ :|:& };:` under `timeout -s KILL 20`): the command did not return within its 40 s client timeout (the follow-up probes ran at 66 s wall) even though the bomb was set to be killed at 20 s; sandbox survived; control plane responded again after **6.5 s**; API 189 ms. The guest user has passwordless `sudo`, so `ulimit` is not a security boundary; the VM, its vCPUs and memory are.
- **CPU spin** (4 spinners, 2 vCPU, 15 s): control-plane exec still answered in 112 ms during the spin; API 150 ms. There is no CPU-time quota: spin runs until the wall-clock timeout.
- **Disk fill** (`dd` 40 000 MiB): wrote 21.47 GB in 35.7 s until `No space left on device`; sandbox still responsive (110 ms); API 161 ms.
- **Process fan-out**: 300 and 1500 detached `sleep`s started and listed; 3000 did not complete before the 60 s client timeout (limit 1870); control plane responsive afterwards.

## 5. Egress

Raw: `exp4-egress*.json`, `exp8-envd-dns.json`; probe: `spikes/e2b/egress-probe.py`. SDK `e2b@2.67.1`; options passed to `Sandbox.create`:

| Config             | Exact SDK options                                                                                        | Server-reported `network`                                      |
| ------------------ | -------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------- |
| control (open)     | `{}`                                                                                                     | none                                                           |
| deny A             | `{ allowInternetAccess: false }`                                                                         | not reported (`null`) but behaves as deny-all                  |
| deny B             | `{ network: { denyOut: [ALL_TRAFFIC] } }` (`"0.0.0.0/0"`)                                                | `{denyOut:["0.0.0.0/0"],allowPublicTraffic:true}`              |
| allow host         | `{ network: { denyOut: [ALL_TRAFFIC], allowOut: ["httpbin.org"] } }` (also `portquiz.net`, `google.com`) | `{allowOut:[…],denyOut:["0.0.0.0/0"],allowPublicTraffic:true}` |
| allow host, no DNS | as above plus `dnsServers: []`                                                                           | `dnsServers: []` echoed                                        |
| allow IP           | `{ network: { denyOut: [ALL_TRAFFIC], allowOut: ["1.1.1.1"] } }`                                         | echoed                                                         |
| deny link-local    | `{ network: { denyOut: ["169.254.0.0/16"] } }`                                                           | echoed                                                         |

Results per test (HTTP code, or curl/socket outcome; "blocked" = timeout or TLS/HTTP reset):

| Test                                                                    | control (open)    | deny-all (A/B)            | deny-all + allow domain                                                                         | deny-all + allow IP `1.1.1.1`             |
| ----------------------------------------------------------------------- | ----------------- | ------------------------- | ----------------------------------------------------------------------------------------------- | ----------------------------------------- |
| HTTPS/HTTP public (`example.com`, `api.github.com`)                     | 200               | blocked (curl 28 timeout) | blocked (curl 35/52)                                                                            | blocked                                   |
| Allowed destination itself                                              | n/a               | n/a                       | `httpbin.org` 200                                                                               | `https://1.1.1.1/` 301                    |
| `169.254.169.254` metadata                                              | **401 reachable** | **401 reachable**         | **401 reachable**                                                                               | **401 reachable**                         |
| `metadata.google.internal`, `fd00:ec2::254`                             | no DNS / no route | blocked                   | blocked                                                                                         | blocked                                   |
| RFC1918 `10.0.0.1`, `172.16.0.1`, `192.168.0.1`, `100.64.0.1` (TCP :80) | timeout           | timeout                   | timeout                                                                                         | timeout                                   |
| Gateway `169.254.0.22`                                                  | timeout           | timeout                   | timeout/refused                                                                                 | timeout                                   |
| DNS to 8.8.8.8 (A and TXT of a unique subdomain; UDP and TCP)           | answered          | blocked                   | **answered (all traffic to 8.8.8.8 open)**                                                      | blocked                                   |
| DNS to 1.1.1.1                                                          | answered          | blocked                   | blocked                                                                                         | **answered** (IP is allowed on all ports) |
| Redirect allowed → disallowed host                                      | n/a               | n/a                       | first hop 302/301, second hop blocked                                                           | n/a                                       |
| Raw IP of an allowed _name_ (Host header)                               | n/a               | blocked                   | blocked                                                                                         | n/a                                       |
| **Allowed Host/SNI → non-allowed IP `104.20.23.154`**                   | n/a               | n/a                       | **HTTP 200** (Host header, all 3 configs); SNI path 200 for `httpbin.org`, 301 for `google.com` | n/a                                       |
| Alt ports `portquiz.net:8080/2222`                                      | HTTP 200          | blocked/no resolution     | TCP connect succeeds (proxy accepts), HTTP reset (curl 56)                                      | n/a                                       |
| Raw non-HTTP bytes to `1.1.1.1:443/:80`                                 | answered          | 0 bytes back              | 0 bytes back                                                                                    | **answered by the real server**           |
| IPv6 (`2606:4700:4700::1111`, `example.com -6`)                         | no route          | no route                  | no route                                                                                        | no route                                  |

Observations that change the design:

- **Metadata.** `169.254.169.254` answers `HTTP/1.1 401`, `Server: Firecracker API`, "No MMDS token provided" — the microVM metadata service. With a session token (PUT to the VM's _own_ MMDS, not any provider credential store) it returned only: `accessTokenHash` (128 chars, masked), `address` (`http://192.0.2.1/logs`), `envID`, `instanceID`. It is **not** blockable with `denyOut` (explicit `169.254.0.0/16` deny left it reachable; allow rules take precedence and the platform appears to pre-allow it). I did not read any credential path or probe the provider's infrastructure. Under ADR 0011's literal text ("block metadata") this is **measured-fail**; the observed content is low-sensitivity but the endpoint's contents are controlled by E2B and can change.
- **Domain allow-lists are Host/SNI filters.** E2B's own docs state domain matching is HTTP `Host` on port 80 and TLS SNI on port 443; "other ports use CIDR-based filtering only"; with any allowed domain, **all traffic to 8.8.8.8** is allowed; blocked TCP connects "may appear successful". I confirmed those and one consequence the docs do not call out: a client that sets `Host` (port 80) or TLS SNI (port 443) to the allowed name but connects to **another IP** is let through (HTTP 200 observed for `httpbin.org` SNI to an unrelated Cloudflare IP that was blocked under its own name), so an attacker server on 443 reachable by IP can receive exfiltrated data while presenting an allowed SNI. Single-domain allow-lists therefore do **not** meet "reject non-approved destinations at the executor boundary".
- `dnsServers: []` removed the 8.8.8.8 hole (both resolvers timed out) but then in-sandbox name resolution fails (`curl httpbin.org` → `000`); pinning the IP (`--resolve`) still worked (HTTP 200), and still suffers from the Host/SNI bypass above.
- IP/CIDR allow rules are enforced at L3, are precise and carry all ports and protocols (including UDP) to that IP.
- IPv6 could not be assessed (no route in any configuration).
- TCP connects are accepted by a transparent proxy even when egress is blocked; "connected" proves nothing, only application data does.

## 6. Credential canaries

Raw: `exp5-canary.json`, `exp5b-canary-root.json`. The host process held the real E2B key and `LAMBDA_CANARY_SECRET=LAMBDA-FAKE-CANARY-<uuid>`; nothing was passed to the sandbox except a deliberate **positive control** (`envs: {CONTROL_CANARY: …}`).

- Fake host-only canary: **0 hits** in env, every `/proc/*/environ`, process arguments and a recursive file grep of `/` (excluding `/proc /sys /dev`), as the default user and again as root (via passwordless `sudo`). The scan commands avoided self-matching.
- Positive control (injected via `envs`): found (6 env/process hits), so the scanner works. It was not on disk.
- E2B API key: no `e2b_[0-9a-f]{20,}`-shaped string anywhere (user and root); the host-side SHA-256 of the real key matched nothing.
- Sandbox env var names: `E2B_EVENTS_ADDRESS E2B_SANDBOX E2B_SANDBOX_ID E2B_TEMPLATE_ID` plus shell basics. `envd`'s own environment: `GOMEMLIMIT GOTRACEBACK HOME INVOCATION_ID JOURNAL_STREAM LANG LOGNAME PATH SHELL SYSTEMD_EXEC_PID USER`. `/.e2b` holds `ENV_ID`, `TEMPLATE_ID`, `BUILD_ID`. `/run/e2b` has CA state and certs (root-only).
- The guest `user` has passwordless `sudo` and can read all guest state; do not treat anything placed in the guest as secret from generated code.
- Not tested: whether the per-sandbox envd access token appears in guest-readable state other than as `accessTokenHash` in MMDS; canary in paused/snapshot contents (**not-run**).

## 7. Bounded output, fan-out, files, ports

Raw: `exp6-output-files.json`, `exp6b-processes.json`, `exp7-ports.json`, `exp8-envd-dns.json`, `goprobe-cap.json`.

- **JS SDK default** `commands.run`: returned the entire 100 MiB stdout (32.4 s; client RSS 80 → 303 MB) and 20 MiB stderr (7.3 s). There is no API or SDK cap.
- **JS SDK callback cap**: `onStdout` counted 64 KiB at 278 ms and called `handle.kill()`, but the client had received **31 252 480 bytes** by the time the wait ended (11.5 s); no producer left behind. Do not enforce byte caps by the JS SDK stream.
- **Go stream cap** (above): exact cap, kill in 88 ms.
- **Fan-out**: 150 concurrent `commands.run` → 150/150 OK in 761 ms; 300 and 1500 background processes OK; 3000 timed out (guest limit 1870). E2B documents 1 500 simultaneous outbound TCP connections per sandbox.
- **Files via SDK**: 1 MiB (0.92 s up / 0.52 s down), 10 MiB (3.0 / 3.6 s), 100 MiB (31.8 / 25.7 s), SHA-256 matched each time; client RSS rose to 653 MB for the 100 MiB case (buffered). A signed download URL (`downloadUrl`) can be streamed and cut off client-side (stopped at 5 MiB). No server-side size cap observed below the disk size.
- **Paths**: `files.read('/tmp/../etc/hostname')` succeeded (`..` normalised); `files.getInfo`/`list` report `type: symlink` and `symlinkTarget`; reading through a symlink to `/etc/passwd` raised `SandboxError` (reason not investigated). envd enforces the guest user's permissions only. All path, symlink, archive and content validation for AH3.2 must be done by Lambda on host-side bytes/metadata.
- **Inbound**: by default `allowPublicTraffic` is true: `https://<port>-<id>.e2b.app/` served a guest HTTP server to an unauthenticated client (200), **including a service bound only to `127.0.0.1`** (envd forwards loopback ports unless `exposeLocalhostPorts:false`). With `network.allowPublicTraffic:false` both returned 403. envd on 49983 unauthenticated: `/health` 204, `/files` and Connect calls 401.

## 8. Cost

Source: e2b.dev/pricing, read 2026-12-09: **$0.000014 per vCPU-second, $0.0000045 per GiB-second**; disk "free"; default `base` = 2 vCPU / 512 MiB. Hobby: one-time $100 credit (some accounts a $5 card payment), 10 concurrent sandboxes, 1-hour sessions, up to 8 vCPU/8 GiB. Pro $150/month, 24 h sessions, 100 concurrent.

- Per sandbox-second (2 vCPU, 0.5 GiB): 2 × 0.000014 + 0.5 × 0.0000045 = **$0.00003025** (≈$0.109/hour; a 60 s task ≈ $0.0018).
- Spike ledger (`sandbox-ledger-summary.json`): **53 sandboxes** (47 created by the JS SDK harness, 6 by the Go probe whose lifetimes are approximated from its own timings), 1 435 sandbox-seconds ≈ **24 sandbox-minutes**, max concurrency 3, longest timeout 290 s. Estimated spend at list price **≈ $0.043**; the file is the exact derivation.
- Dashboard/billing: the key-authenticated OpenAPI at the pinned commit has no usage or invoice endpoint (only team metrics requiring a team ID); the dashboard was not visible via API, so actual charged amount is **unverified** (expected to be drawn from free credit).
- Paused sandbox or snapshot storage pricing was not found on the pricing page and was not measured.

## 9. Residency, retention and terms

- Privacy policy: data "may be transferred to, stored and processed outside of your jurisdiction, specifically the USA"; no region selector or named sub-processors; usage data expires after 13 months; **sandbox contents (code, files, outputs) are not addressed**. Contact the vendor or obtain a DPA for sandbox data retention, paused/snapshot retention and deletion.
- Terms: no uptime SLA, service "AS IS", liability cap = 12 months' fees or $1 000; the company may suspend "for any or no reason"; 30 days' notice for material discontinuation; 12-month backward-compatibility effort. The Prohibited Conduct clause bars attempts to "assess, probe, monitor, scan or test the vulnerability" of the services or to circumvent security measures **with no carve-out for authorized testing**. This spike's adversarial tests ran inside sandboxes the account created, against a fixed list of public destinations and the VM's own metadata service; it did not probe E2B infrastructure beyond that. Whether that is within terms was not confirmed with E2B and is an owner/legal question. Adversarial isolation tests in AH3.4 should have E2B's written consent first.
- Self-hosting (`e2b-dev/infra`, Apache-2.0) exists; not evaluated.

## Sandbox ledger

Authoritative file: `raw/e2b-spike-2026-12-09/sandbox-ledger-summary.json` (every ID, experiment, created/ended timestamps, lifetime, cost) and `ledger.jsonl` (append-only events). Final API check (`final-list-check.json`, `verify-clean.mjs`): **0 running or paused sandboxes and 0 persisted snapshots** at 2026-12-09T22:27:44Z, after the last sandbox was created.

## Residual risks and untested

- Metadata endpoint reachable under deny-all; content controlled by E2B.
- Domain allow-lists bypassable via Host/SNI to arbitrary IPs; DNS exfiltration through 8.8.8.8 unless `dnsServers: []`.
- Default public inbound exposure; must always set `allowPublicTraffic:false` and `exposeLocalhostPorts:false`.
- Passwordless root in the guest; guest-side limits are advisory.
- No server-side output cap, no per-process CPU-time cap, no storage-quota setting.
- Unofficial Go integration with a vendor wire contract that moves weekly; hand-rolled Connect framing.
- Terms prohibit unauthorized security testing; no stated sandbox data retention/residency; no SLA.
- Single-sample pause/resume; no evidence about long pauses, retention, or secrets inside snapshots.
- Latency is client-location dependent; N=12 cold samples.
- IPv6 policy untestable; DNS-exfiltration observed only as resolver reachability (no authoritative server of ours to observe queries).
- Not run: Cloudflare Code Mode, separate hardened executor (no account/access); custom templates (spend/scope); bridge-token revocation (no bridge yet); R2 artifact transfer (no owner yet).
