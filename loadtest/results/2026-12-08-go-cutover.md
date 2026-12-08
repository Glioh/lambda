# Go cutover comparison (2026-12-08)

Compared with the committed 2026-12-05 TypeScript baseline on the same Windows
machine and local Docker PostgreSQL 17. Go HTTP uses the real Huma/domain/pgx path,
with test-only identity injection and discarded logs. Fifty reusable HTTP connections,
twenty seconds per route, 500 Pro Users, 3,500 Workspaces and 70,000 Messages.
Raw Go results: `raw/go-cutover-routes.json`.

| Route    | TypeScript req/s | Go req/s | Ratio | Go p50 ms | Go p99 ms |
| -------- | ---------------: | -------: | ----: | --------: | --------: |
| health   |           38,126 |  115,495 | 3.03x |      0.00 |      2.70 |
| list     |            7,456 |    9,303 | 1.25x |      4.89 |     11.38 |
| project  |            7,240 |   10,581 | 1.46x |      4.50 |      8.62 |
| messages |            2,272 |    4,878 | 2.15x |      9.60 |     22.44 |
| usage    |            7,067 |    8,840 | 1.25x |      5.28 |     12.36 |
| rename   |            5,238 |    7,647 | 1.46x |      6.35 |     10.32 |
| send     |            1,142 |    2,386 | 2.09x |     20.55 |     28.81 |
| start    |            1,755 |    2,341 | 1.33x |     19.23 |     68.23 |

All Go route responses were 2xx; the baseline recorded 500s under concurrent first
Credit charges. Correctness is covered separately by permanent PostgreSQL race tests.
The benchmark creates and drops its own database and does not refund real Credits.

Limits: the new harness uses Go HTTP clients rather than autocannon. Seeded histories
have a fixed twenty Messages, whereas the baseline randomized history sizes and lengths.
Go separates Chat and Workspace IDs, lists cursor pages and uses stronger transaction
and completion semantics. These are observed whole-system results, not isolated language
speedups or a statistically controlled microbenchmark. CPU and Node event-loop metrics
are not comparable and are omitted. The original baseline retains its raw k6 results;
its obsolete journey was removed rather than maintained as a second application.

The production web build, generated client, full workspace tests, and request/provider
logging are checked independently. Earlier authenticated browser evidence for real WorkOS,
OpenAI and R2 is in `docs/research/go-05-09-acceptance.md`.

## Streams

Mock TTFT 300 ms, token gaps 20 ms, 80�320 tokens. Chats are prepared with at most
twenty concurrent paid setup requests; stream requests allow up to 500 connections.
Raw: `raw/go-cutover-streams.json`. The original baseline used a Node mock whose
Windows timers produced approximately 31 ms token gaps; Go uses its Go mock. TTFT
comparison is informative; total duration and inter-token timing are not directly comparable.
Stream starts overlap setup and are not a synchronized barrier, unlike the original probe.

| Streams | TypeScript TTFT p50 ms | Go TTFT p50 ms | Go TTFT p99 ms | Go failures |
| ------: | ---------------------: | -------------: | -------------: | ----------: |
|       1 |                    363 |         304.84 |         304.84 |           0 |
|      10 |                    344 |         307.73 |         313.73 |           0 |
|      50 |                    386 |         312.49 |         340.25 |           0 |
|     100 |                    442 |         317.00 |        2307.12 |           0 |
|     200 |                    536 |         311.29 |         323.16 |           0 |
|     400 |                    698 |         312.75 |         337.14 |           0 |

An initial unbounded 400-Chat setup burst hit Windows loopback connection refusals.
Bounding setup to twenty, matching the baseline preparation policy, resolved this.
No app-side inference retries or extra Credit charges were introduced. Permanent lifecycle
regressions verify saved answers separately from this timing probe.

The 100-stream run had a 2.3-second p99 outlier despite zero failures. A single local
run does not establish a production latency SLO; no statistical confidence claim is made.
