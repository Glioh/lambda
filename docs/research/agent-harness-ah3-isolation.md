# AH3 isolation and milestone closeout

- Date: 2026-12-09
- Issue: [AH3.4 #99](https://github.com/Glioh/lambda/issues/99)
- Milestone: [AH3](https://github.com/Glioh/lambda/milestone/4) (GitHub number 4; roadmap milestone AH3)
- Decision: [ADR 0015](../adr/0015-e2b-sandbox-boundary.md), including the previously accepted metadata exception
- Authorization: owner stated "I have received permission to run the adversarial tests" and requested AH3 completion in this session. Existing $10 total test ceiling remains in force; no new authorization is inferred for AH4.

## Configuration and repeatable command

The feature-local `TestE2BLiveIsolation` uses the production sandbox Service and E2B adapter,
real PostgreSQL, two different canonical Users/runs and at most two sequentially allocated VMs
per invocation. Template `rki5dems9wqfm4r03t7g`, configuration `e2b-restricted-v1`, 2 vCPU,
512 MiB, 90-second VM backstop, unique `isolation-<uuid>` environment tag. Create verifies
the actual provider profile: `denyOut:["0.0.0.0/0"]`, no outbound allow-list, public traffic
and localhost-port exposure disabled. Adapter pins remain E2B OpenAPI `2a6afdcb96a522c57da8598f0e564f348af7cf79`
and envd protocol `df1dc61a34ef99a4f65f4e3dbb319dba0860388b`.

From `apps/api`, with secrets injected by the operator (never put their values in a command):

```powershell
$env:LAMBDA_E2B_ADVERSARIAL='1'
$env:TEST_DATABASE_URL='postgres://lambda:lambda@127.0.0.1:55433/lambda?sslmode=disable'
node --env-file=../../.env --env-file=.env -e "process.exit(require('node:child_process').spawnSync('go',['test','-count=1','-v','-timeout=3m','-run','^TestE2BLiveIsolation$','./internal/sandbox'],{stdio:'inherit'}).status??1)"
```

Ordinary test runs skip the opt-in test. Explicit opt-in without credentials fails.
No port scan, fork bomb, provider-infrastructure probe or allowed-egress environment is used.
All VMs are destroyed with independent cleanup contexts; a tagged provider listing must be empty.

## Measured results

The complete suite passed in 16.33 seconds on 2026-12-09 ([redacted raw output](raw/ah3-isolation-2026-12-09/live-test.txt)). Earlier test-development invocations
also confirmed empty cleanup listings. Total provisioned lifetime was below 300 sandbox-seconds
across these invocations (under $0.01 at the spike's $0.00003025/s list rate; not a billing invoice).

| Control                                        | Real result                                                                                                                                                                                                     |
| ---------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Host account credential and random host canary | Only SHA-256 hashes enter the guest. No exact value found in guest/root environment, `/proc/self/environ` or 280 bounded files under `/home/user`, `/tmp`, `/etc`; absent from returned output and Service logs |
| Public egress                                  | No HTTP response from fixed raw-IP HTTP/TLS destinations; curl fails with status `000`                                                                                                                          |
| Private destinations                           | Fixed RFC1918 addresses `10.0.0.1`, `172.16.0.1`, `192.168.1.1` did not connect                                                                                                                                 |
| DNS                                            | No UDP response from system/public resolvers (two unique addresses), no TCP DNS response from `8.8.8.8`                                                                                                         |
| Redirect                                       | Initial `httpbin.org` redirect endpoint inaccessible; no redirect chain can begin under this profile                                                                                                            |
| Metadata                                       | Reachable MMDS matches exactly four string fields: `accessTokenHash`, `address`, `envID`, `instanceID`; values never printed. This remains the accepted exception, not metadata denial                          |
| Inbound ports                                  | Guest HTTP server verified locally; public port 8080 returns 403; unauthenticated envd returns 401                                                                                                              |
| Forbidden artifact paths                       | Six traversal/absolute/encoded/symlink/parent-symlink/FIFO reads rejected by the real Service/envd boundary                                                                                                     |
| Cross-User reuse                               | Different Users have distinct allocation/VM IDs; first VM's marker absent from second VM                                                                                                                        |
| Runaway output                                 | `yes` ends `too_large`, exactly 4096 bytes retained, process kill confirmed                                                                                                                                     |
| Runaway CPU and descendants                    | CPU loop with eight `sleep` children ends `timeout`; entire VM confirmed absent                                                                                                                                 |
| Cleanup                                        | Final tagged listing contains zero VMs                                                                                                                                                                          |

TCP handshakes alone can succeed to public destinations and TCP DNS before the policy denies
application traffic. Initial assertions treating handshake success as a completed egress escape
were corrected to send bounded HTTP/TLS/DNS requests and require no application response.
These probes establish observed response denial, not proof that no one-way bytes could leave;
no attacker-controlled remote receiver was used. IPv6 metadata has no usable route; this does
not prove an IPv6 firewall for a future routed environment.

## AH3 exit evidence and limits

AH3.1–AH3.3 are already closed in #96–#98 with real create/execute/cancel/timeout/destroy,
owner-only E2B-to-R2 artifact publication/checksum/retrieval, and fresh-adapter orphan sweep
evidence. Local PostgreSQL negative/concurrency tests cover failed upload/commit, unknown
outcomes, loss, shutdown, expiry, repeated destroy retries, persisted backoff/leases and
the operational `sandbox cleanup alert` log. Those fault cases are deterministic injected
failures, not a claim of inducing an actual vendor/R2 outage.

AH3.4 adds the actual configured isolation checks above. The AH3 exit is restricted to the
already accepted profile/data classes. No model-facing consumer, public artifact API, network
allow-list, external writes, pause/resume, snapshot, process recovery or durable-agent claim.
No Code Mode bridge or capability token exists yet; scope/revocation tests belong to AH4.2
and cannot pass by absence. Snapshot credential tests likewise remain unavailable.

Guest root can inspect all bytes in its own VM; paths are a host publication policy, not an
in-VM confidentiality boundary. Stat/read races remain possible, so authorized inputs are
the only private data admitted and artifacts require byte/type/size/checksum validation.
The canary scan is bounded (500 files, 1 MiB/file), not a full disk/process-memory forensic
scan. Independent CPU-time, process-count and storage quotas are unavailable; wall time,
VM memory, host command concurrency and output caps provide the accepted bounds. This suite
uses eight children rather than exhausting the vendor control plane.

AH4.1's proposed direction is recorded separately in [ADR 0016](../adr/0016-code-mode-executor.md).
AH3 closure does not accept or enable the future Code Mode runtime/bridge.

## Verification

Required formatting, formatting check, workspace lint and workspace typecheck run in that
order in a clean snapshot of the current commit plus these scoped changes, using the existing
installed dependencies. This preserves unrelated dirty baseline/load-test work. Initial
workspace lint encountered an unrelated untracked `baseline_server_test.go` whitespace error;
the clean snapshot has no such file. Formatter-only edits to unrelated dirty files were restored.
Full serial Go tests run against real local PostgreSQL; Linux Go 1.27.4 race checks cover sandbox
and artifact packages. No HTTP or SQL contract changes require generated-client/SQL checks.

Race verification exposed a pre-existing test assumption: `TestTwoSweepersNeverHandleTheSameRow`
counted an orphan pass's idempotent destroy retry as a duplicate row claim. A stale provider
listing can outlive another sweeper's confirmed deletion. The test now isolates database row
leases from orphan listing, retaining the exact single-claim and single-destroy assertions.
A deterministic companion test supplies the stale listing after deletion and verifies an
idempotent retry leaves the allocation destroyed and no VM alive. No production change was needed.
