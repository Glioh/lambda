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

Set `GO_BENCH_STREAM_ONLY=1` to run only stream probes and save a separate
`results/raw/go-cutover-streams.json`. Stream probes use up to 500 connections;
route probes use 50 reusable connections.
