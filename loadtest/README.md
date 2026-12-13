# Go cutover benchmarks

The committed TypeScript baseline and raw measurements remain in `results/`.
The obsolete TypeScript servers, Prisma seed scripts and k6 journey were removed at
cutover. The current harness lives beside the API HTTP tests as
`apps/api/test/cutover_benchmark_test.go`. Authentication injection exists only in tests.
It creates and drops its own database; it never changes the development database.

From `apps/api`, set `TEST_DATABASE_URL` to a local PostgreSQL server with database
creation rights, then set `GO_CUTOVER_BENCH=1` and run:

```text
go test ./test -run '^TestCutoverBenchmark$' -count=1 -v -timeout 15m
```

Default duration is twenty seconds per route with fifty concurrent clients. An optional
`GO_BENCH_DURATION` Go duration shortens local smoke checks. The harness seeds 500 Pro Users,
3,500 Workspaces and 70,000 Messages. It writes `results/raw/go-cutover-routes.json`.
The separate mock provider uses 300 ms TTFT and 20 ms token gaps with 80�320 tokens.
No real provider, WorkOS account or R2 bucket is called. Only a test principal resolver
is used; production accepts verified Bearer tokens.

Benchmarks exclude JWT network bootstrap and external User directory synchronization.
Use the permanent lifecycle tests for billing, isolation, timeout and persistence correctness.

The separate AH8 mixed Chat/request-owned/durable soak lives beside the durable
tests. From the repo root on Windows, run
`pwsh -NoProfile -File loadtest/run-mixed-soak.ps1`. Its defaults are two-minute
Chat-only controls around a thirty-minute, fifty-User mixed phase with periodic
worker subprocess restarts. It requires the local API compose services, creates
its own database and task queue, and never calls a paid provider or E2B. See the
[full protocol, results and limits](../docs/research/agent-harness-ah8-mixed-soak.md).
The output directory must be fresh; use `-OutDir` for a repeat. The analyzer exits
nonzero when any measurement/correctness/stability gate fails, preserving the raw
evidence for diagnosis.

Set `GO_BENCH_STREAM_ONLY=1` to run only stream probes and save a separate
`results/raw/go-cutover-streams.json`. Stream probes use up to 500 connections;
route probes use 50 reusable connections.

## Original-baseline comparison harness

The cutover probe above is a quick Go-only check. For comparison with GO-01, use the
restored autocannon/Node/k6 runners. Their source is adapted from commit `a6764d1`;
production TypeScript backend code and Prisma are not restored.

Start the disposable PostgreSQL in this directory with `docker compose up -d --wait`.
From `apps/api`, set `TEST_DATABASE_URL` to
`postgres://bench:bench@localhost:55432/lambda_bench?sslmode=disable`, set
`GO_BASELINE_SERVER=1` and run:

```text
go test ./test -run '^TestBaselineServer$' -count=1 -v -timeout 60m
```

This test-only server listens on port 4400, creates a random disposable database and
removes it on orderly stop. Never expose its port publicly: reset, fixture and identity
injection endpoints are deliberately available only in this test executable.
The production API binary does not contain this server.

Start `apps/api/cmd/mockllm` separately on port 4200. The fixture calls it using
explicit IPv4 (`127.0.0.1`), matching its listener; localhost may resolve to IPv6 on Windows. For routes and synchronized streams,
set `MOCK_TTFT_JITTER_MS=0` and `MOCK_ITL_JITTER_MS=0`. For sessions use the original
defaults: 100 ms TTFT jitter and 8 ms token-gap jitter. Inference and automatic titles
both call this local mock; no real provider or User Credits are used.

From the repository root:

```text
node --import tsx loadtest/src/run-control.ts fixture
npm run bench:routes --workspace @lambda/loadtest
node --import tsx loadtest/src/run-control.ts db
node --import tsx loadtest/src/run-control.ts reset
node --import tsx loadtest/src/run-control.ts fixture
```

Set `STREAM_LEVELS=1,10,50,100,200,400`, then run
`npm run bench:streams --workspace @lambda/loadtest`. This prepares Chats in batches of
20 and starts all streams together, measuring token gaps and verifying completed answers
through the owned messages API. It never retries inference.

Restart the mock with default jitter, then run
`node --import tsx loadtest/src/session-suite.ts`. This executes the original full load
and stress schedules with RATE=2, including natural think times and graceful completion.
Each profile reseeds, resets query statistics, writes its User fixture, and records
10-second CPU/RSS/heap samples and a final query report. k6 2.4.0 runs in Docker as in
the baseline; Docker Desktop networking limits therefore still apply. CPU sampling uses
PowerShell on Windows, matching the baseline host. Go has no Node event-loop metric.

Session images use synthetic 150,008-byte private objects and ready metadata in the
isolated test store. This matches the old fixture size and tests inference payload handling;
it excludes real R2 upload/download latency and image validation. Titles run automatically
inside Go's completion lifecycle; the removed standalone title endpoint is not simulated.

Use `node --import tsx loadtest/src/run-control.ts stop` to stop the server and drop its
fixture database. Raw JSON results are saved in `results/raw/`; working fixtures and
progress logs stay ignored in `.data/`.
