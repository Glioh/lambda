# Load tests

Benchmarks Lambda's backend with simulated Users against a disposable local Postgres and
a mock OpenAI-compatible LLM. The same scripts measure the TypeScript backend today and
the Go backend after the rewrite (#78, #76).

## What runs

| Piece                             | Purpose                                                                            |
| --------------------------------- | ---------------------------------------------------------------------------------- |
| `compose.yaml`                    | Postgres 17 on port 55432 with `pg_stat_statements`                                |
| `apps/api/cmd/mockllm`            | OpenAI-compatible streaming mock with configurable latency and errors (Go)         |
| `apps/api-legacy/bench/server.ts` | The real Fastify app, authenticated by `x-bench-user` / `x-bench-plan` headers     |
| `apps/web/bench/chat-server.ts`   | The real Next.js chat route and completion pipeline, outside Next.js               |
| `src/seed.ts`                     | Resets the database and seeds Users with Project Workspaces and history            |
| `src/route-bench.ts`              | autocannon throughput/latency per API route, with server CPU and event-loop use    |
| `src/stream-probe.ts`             | Chat streaming TTFT, gaps between tokens, failures, and persistence by concurrency |
| `k6/journey.ts`                   | Realistic User sessions (create, stream while polling, follow-ups, retry, ...)     |
| `src/db-report.ts`                | Top queries from `pg_stat_statements`                                              |

The bench servers refuse to start unless `DATABASE_URL` is local and `OPENAI_BASE_URL` is
not the real OpenAI API (`src/guard.ts`). Settings live in `bench.env` (no secrets).

## Run

From the repo root, with Docker running:

```bash
npm run db:up --workspace @lambda/loadtest     # Postgres container
npm run db:setup --workspace @lambda/loadtest  # legacy schema + pg_stat_statements
npm run seed --workspace @lambda/loadtest      # 500 Users by default (SEED_USERS=...)
npm run servers --workspace @lambda/loadtest   # mock LLM :4200, API :4000, chat :4100 (Ctrl+C stops all)
```

In a second terminal:

```bash
npm run bench:routes --workspace @lambda/loadtest              # ROUTE_CONNECTIONS, ROUTE_DURATION_S, ROUTES
npm run bench:streams --workspace @lambda/loadtest             # STREAM_LEVELS=1,10,50,100,200
npm run k6 --workspace @lambda/loadtest -- smoke THINK_SCALE=0.05
npm run k6 --workspace @lambda/loadtest -- load RATE=2          # also: stress, spike, soak
npm run db:report --workspace @lambda/loadtest -- --reset      # before a run; without --reset after it
npm run db:down --workspace @lambda/loadtest                   # remove the container and data
```

k6 runs in the `grafana/k6` Docker image and reaches the host through
`host.docker.internal`; nothing needs installing beyond Docker. Re-seed between full runs
so data growth from earlier runs doesn't skew results.

Raw outputs go to `results/raw/`; write the summary for a run in `results/`.

## Reading results

- Start the servers with `MOCK_TTFT_JITTER_MS=0 MOCK_ITL_JITTER_MS=0` for route and stream
  benchmarks, so TTFT overhead is measured against a fixed mock TTFT.
- On Windows, Node timers tick at ~15.6 ms, so event-loop delay never drops below ~15 ms;
  use event-loop utilization (ELU) rather than delay. Compare token gaps against the
  1-stream result.
- The 2026-12-05 TypeScript baseline ran against the former Node mock, whose 20 ms token
  gap showed up as ~31 ms on Windows. The Go mock keeps 20 ms, so re-run the TypeScript
  baseline with it before comparing token gaps with the Go API.
- The local database has near-zero network latency. A hosted database (Neon) adds a round
  trip per query, so per-request latency in production is higher than measured here.
- To benchmark the Go API later, point the runners at it with `BENCH_API_URL` /
  `BENCH_CHAT_URL` (Node runners) or `API_URL` / `CHAT_URL` (k6). The Go server must accept
  the same `x-bench-user` / `x-bench-plan` headers in its benchmark mode.
