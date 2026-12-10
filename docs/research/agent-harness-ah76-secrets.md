# AH7.6 secrets manager: implementation, verification and benchmarks

- Issue: [#123](https://github.com/Glioh/lambda/issues/123) (parent [#82](https://github.com/Glioh/lambda/issues/82))
- Decision: [ADR 0018](../adr/0018-secrets-manager.md); owner section in [`apps/api/ARCHITECTURE.md`](../../apps/api/ARCHITECTURE.md)
- Branch: `feat/ah76-secrets-manager`, based on `1652e9f` (AH5 published)
- No real tokens, paid services or cloud KMS were used.

## What exists

| Piece                      | Location                                                                                         |
| -------------------------- | ------------------------------------------------------------------------------------------------ |
| Schema                     | `apps/api/migrations/00021_secrets.sql` (`user_secrets`, `secret_access_events`)                 |
| Queries                    | `apps/api/internal/database/queries/secrets/secrets.sql` → `internal/secrets/internal/secretsdb` |
| Envelope, ring, rewrap     | `apps/api/internal/secrets/envelope.go`                                                          |
| Redacting value            | `apps/api/internal/secrets/value.go`                                                             |
| Owner ops, Resolve, Rotate | `apps/api/internal/secrets/service.go`                                                           |
| HTTP                       | `apps/api/internal/httpapi/secrets.go`; generated client in `packages/api-client`                |
| Config                     | `apps/api/internal/config/secrets.go` (`SECRETS_KEK_RING`, `SECRETS_ACTIVE_KEK`)                 |
| Rotation command           | `apps/api/cmd/secretsrotate`                                                                     |
| Connector wiring           | `apps/api/internal/agent/connector.go` (`launch` resolves per child process)                     |

Production still does not register the GitHub MCP connector; enabling it remains gated by ADR 0011.

## Evidence

| Acceptance item                                     | Tests                                                                                                                                                                                                                                                       |
| --------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Round trip; tamper fails closed                     | `TestEnvelopeRoundTrip`, `TestEnvelopeTamperFailsClosed` (rapid: User/secret/version/purpose AAD, stored KEK ID, relabelled KEK, any single byte)                                                                                                           |
| Stored-envelope decoder                             | `FuzzDecodeEnvelope`: accepted inputs are canonical, in format, and nothing but the genuine envelope opens (≈5.6 M execs in 30 s locally, no failures)                                                                                                      |
| Ownership, cross-User denial                        | `TestResolveRequiresARunningRunOfTheOwner`, `TestSecretRoutesAreWriteOnlyAndOwnerScoped`, `TestPinnedGitHubConnectorResolvesTheOwningUsersToken`, stateful `TestSecretLifecycleMatchesModel`                                                                |
| Revoke races                                        | `TestResolveWaitingOnRevokeIsDenied` (resolve blocked on an uncommitted revoke is denied), `TestRevokeRacesResolve` (no release after Revoke returns; audit rows = releases)                                                                                |
| Concurrent writes                                   | `TestConcurrentPutsAndResolves` (16 concurrent puts → one row at version 16; every resolve opens a written value)                                                                                                                                           |
| Chat/User deletion                                  | `TestChatAndUserDeletion` (Chat deletion keeps the secret, nulls the audit run link and denies the deleted run; User deletion removes secret and history)                                                                                                   |
| Rotation                                            | `TestRotationDuringReads` (concurrent reads succeed; afterwards a ring without the retired KEK opens all), `TestRotationReportsUnopenableEnvelopes`                                                                                                         |
| Canaries: logs, errors, HTTP, rows, agent, payloads | `TestValueRedactsEveryEncoding` (fmt verbs, JSON incl. activity-style structs, text, XML, gob, slog JSON/text), `TestValueCannotBeDecoded`, `TestIntegrityFailuresFailClosed`, HTTP canary test, policy corpus (MCP canary now delivered through `secrets`) |

The HTTP canary test found a real leak during implementation: Huma copies the entire request body
into validation and decode problem responses. The put route therefore reads its raw body and decodes
it with fixed messages; the schema is attached to the OpenAPI operation by hand.

**Temporal payload rule.** `secrets.Value` marshals to `"[REDACTED]"` through JSON (Temporal's default
payload converter for non-proto structs), text and gob, and refuses to unmarshal. An activity must
call `Resolve` itself and must not accept or return a `Value`.

## Benchmarks

Machine: Intel Core i7-13700F (16 cores / 24 threads), 32 GB RAM, Solidigm NVMe SSD, Windows 11
(10.0.26200), Go 1.27.4 windows/amd64. PostgreSQL 17.12 (`synchronous_commit=on`, `fsync=on`) in
Docker 29.1.3 on WSL2 (kernel 6.6.87.2, 24 vCPU, 15.5 GiB), reached over localhost port 55433.
Command: `go test ./internal/secrets/ -run '^$' -bench . -benchmem` with `TEST_DATABASE_URL` set.
The database benchmarks time the full operation: transaction, row lock, crypto and the audit row.
`BenchmarkRotate` is the cost per re-wrapped envelope in one `Rotate` pass over b.N envelopes,
using batches of 100 and one transaction per envelope. The value is 93 bytes, the length of a
fine-grained GitHub token.

| Benchmark                                  | Run A median (count=3) | Run B median (count=5) |   B/op | allocs/op |
| ------------------------------------------ | ---------------------: | ---------------------: | -----: | --------: |
| `BenchmarkSealValue` (crypto only)         |                 931 ns |                1.53 �s |   1952 |         8 |
| `BenchmarkOpenValue` (crypto only)         |                 948 ns |                1.50 �s |   1860 |         9 |
| `BenchmarkRewrap` (crypto only)            |                 662 ns |                1.04 �s |    739 |         8 |
| `BenchmarkPut`                             |                1.69 ms |                2.93 ms | 8.3 KB |       175 |
| `BenchmarkResolve`                         |                1.75 ms |                2.97 ms | 8.3 KB |       182 |
| `BenchmarkResolveParallel` (24 goroutines) |               0.247 ms |               0.398 ms | 8.9 KB |       184 |
| `BenchmarkRotate` (per envelope)           |                1.81 ms |                2.77 ms | 5.0 KB |       113 |

Run A ran before `Service.put` was split into helper functions; the split changed no behaviour.
Run B ran on the final code. Other agent sessions were active on the machine during Run B. Its
crypto-only results are also about 60% slower, and those make no database calls, so the gap is
CPU contention, not a regression. Read the two runs as a range.

Interpretation: crypto costs about 1 �s per operation. Database round trips and the synchronous
commit (with its audit insert) account for nearly all of each operation's time. Parallel resolves
for one secret scale to about 2,500�4,000 per second, even though every one takes a share lock and
writes an audit row. At about 2 ms per envelope, rotating 10,000 envelopes takes roughly 20�30 s.

## Limitations

- The KEK ring is in process configuration; anyone with it and database access can decrypt. No KMS.
- Go strings cannot be zeroed: `Reveal` copies into the child environment string.
- Each resolution writes an audit row (≈ one extra round trip). At high call rates, consider batching.
- Rotation uses one transaction per envelope. That is simple and safe, but each envelope costs about one commit.
- A retired KEK must stay in every process's ring until `cmd/secretsrotate` reports `remaining=0`.
  Processes with an older ring cannot open envelopes re-wrapped under a KEK they lack, so roll the ring
  out before rotating.
- `-race` needs cgo, and the Windows host has no C compiler. Race runs used a `golang:1.27.4` Linux container
  against the same PostgreSQL.
- Migration number 00021 may need renumbering if another branch claims it first.
