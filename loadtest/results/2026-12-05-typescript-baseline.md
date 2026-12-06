# Baseline: TypeScript backend (2026-12-05)

Baseline for #78, measured before the Go rewrite. Re-run the same scripts against the Go
API at cutover (#76) and compare against these numbers.

## Environment

| Item           | Value                                                                       |
| -------------- | --------------------------------------------------------------------------- |
| Machine        | Intel i7-13700F (16 cores / 24 threads), 32 GB RAM, Windows 11              |
| Runtime        | Node.js 24.13.0, `NODE_ENV=production`, `LOG_LEVEL=warn`                    |
| Backend        | Fastify API (`apps/api`) + Next.js chat route hosted by `apps/web/bench`    |
| Database       | Postgres 17 in Docker Desktop on the same machine (`loadtest/compose.yaml`) |
| Model          | Mock LLM: TTFT 300 ms, 20 ms between tokens, 80–320 tokens per response     |
| Load generator | autocannon and a Node probe on the host; k6 2.4.0 in Docker                 |
| Data           | 500 Users, ~3,300 Project Workspaces, ~69,000 Messages (re-seeded per run)  |

Code under test: branch `refactor/seperate-logic-and-refactor` at `522faa4` plus this
benchmark harness.

## 1. Per-route throughput (autocannon)

50 connections, 20 s per route, random seeded User and Project Workspace per request,
mock jitter off. Raw: `raw/routes-2026-12-05T23-35-08-852Z.json`.

| Route                             | req/s  | p50 ms | p90 ms | p99 ms | non-2xx  | API CPU | ELU  |
| --------------------------------- | ------ | ------ | ------ | ------ | -------- | ------- | ---- |
| `GET /api/health` (no DB)         | 38,126 | 1      | 1      | 2      | 0        | 95%     | 0.94 |
| `GET /api/projects`               | 7,456  | 6      | 9      | 11     | 0        | 368%    | 1.00 |
| `GET /api/projects/:id`           | 7,240  | 6      | 9      | 11     | 0        | 354%    | 1.00 |
| `GET /api/projects/:id/messages`  | 2,272  | 21     | 25     | 29     | 0        | 445%    | 1.00 |
| `GET /api/usage`                  | 7,067  | 6      | 9      | 11     | 0        | 411%    | 1.00 |
| `PATCH /api/projects/:id`         | 5,238  | 9      | 11     | 15     | 0        | 387%    | 0.99 |
| `POST /api/projects/:id/messages` | 1,142  | 41     | 52     | 79     | 8 (500)  | 456%    | 0.99 |
| `POST /api/projects`              | 1,755  | 27     | 33     | 42     | 14 (500) | 457%    | 0.99 |

CPU above 100% is Prisma's query engine running on its own threads. ELU is the share of
time the event loop was busy.

## 2. Chat streaming by concurrency (stream probe)

All streams start at the same instant (a worst-case burst), with mock jitter off. Raw:
`raw/streams-2026-12-05T23-36-19-207Z.json`.

| Streams | TTFT p50 ms | TTFT p99 ms | Overhead p50 ms | Token gap p50 ms | Token gap p99 ms | Failures | Saved   | Chat CPU | ELU  |
| ------- | ----------- | ----------- | --------------- | ---------------- | ---------------- | -------- | ------- | -------- | ---- |
| 1       | 363         | 363         | 63              | 31.1             | 33.5             | 0        | 1/1     | 6%       | 0.02 |
| 10      | 344         | 359         | 44              | 30.9             | 33.6             | 0        | 10/10   | 7%       | 0.04 |
| 50      | 386         | 398         | 86              | 31.0             | 33.8             | 0        | 50/50   | 14%      | 0.10 |
| 100     | 442         | 444         | 142             | 31.1             | 34.7             | 0        | 100/100 | 18%      | 0.16 |
| 200     | 536         | 554         | 236             | 30.9             | 34.5             | 0        | 200/200 | 31%      | 0.23 |
| 400     | 698         | 747         | 398             | 31.0             | 35.4             | 0        | 400/400 | 49%      | 0.38 |

Overhead is TTFT minus the mock's 300 ms. The ~31 ms token gap is the mock's 20 ms gap
rounded up by the Windows timer tick, and stays flat at every concurrency.

## 3. Realistic User sessions (k6)

The k6 journey: create a chat, stream the answer while polling messages every 1.5 s,
generate a title, send follow-ups, and occasionally retry, edit, rename or delete. Real
think times, mock jitter on.

| Run                         | Sessions | Requests | API p50 | API p95 | API p99¹ | API failures | Stream p50 / p95 | Stream failures² | API CPU / ELU | Chat CPU / ELU |
| --------------------------- | -------- | -------- | ------- | ------- | -------- | ------------ | ---------------- | ---------------- | ------------- | -------------- |
| `load`, 2 new sessions/s    | 689      | 27,139   | 2.4 ms  | 7.7 ms  | 314 ms   | 0.00%        | 5.7 s / 9.0 s    | 30 (1.3%)        | 12% / 0.03    | 9% / 0.08      |
| `stress`, 2 → 16 sessions/s | 2,819    | 118,083  | 2.7 ms  | 8.6 ms  | 303 ms   | 0.02%        | 5.6 s / 9.0 s    | 587 (6%)         | 29% / 0.09    | 27% / 0.23     |

Raw: `raw/k6-load-2026-12-05T23-57-35-680Z.json`, `raw/k6-stress-2026-12-05T23-45-20-098Z.json`,
server metrics in `raw/server-*.json`. Stress peaked at about 1,900 concurrent simulated Users.

1. API p99 includes `generate-title`, which waits on the mock LLM (~300 ms).
2. Every stream failure except 4 was `dial: i/o timeout`: k6 couldn't open a TCP connection
   from Docker to the host. A separate test opening ~600 new connections/s from Docker
   failed equally on the API and chat ports, including the no-DB health route that serves
   38k req/s from the host. So this is a Docker Desktop networking limit, not Lambda's.
   The other 4 were HTTP 404 from the chat route and are unexplained (see findings).

## 4. Database (pg_stat_statements)

Postgres is not a bottleneck locally: every hot query averages 0.01–0.13 ms. Raw:
`raw/db-*.json`. Top queries by total time:

- **Load run:** the expired-Usage `DELETE` (56,949 calls), the message-history `SELECT`
  (12,933), Message `INSERT`s, and Project `SELECT`s.
- **Route run:** Project rename `UPDATE`, message-history `SELECT`, Message `INSERT`, Usage
  `UPDATE`.

## Findings

1. **Prisma and Node CPU set the ceiling, not Postgres.** Fastify alone serves 38k req/s.
   Adding one Prisma query drops a route to ~7k req/s with the event loop saturated
   (ELU 1.0) and 350–450% CPU, while the queries themselves take under 0.1 ms. This is the
   clearest per-request gain the Go rewrite (pgx + sqlc) can deliver.
2. **Leak: a new rate limiter on every Credit operation.** `usageRepository` builds a new
   `RateLimiterPrisma` per call, and each instance starts a cleanup timer that re-arms every
   5 minutes, forever (`rate-limiter-flexible` 11.0.0). Instances pile up without limit, and
   each runs `DELETE FROM "Usage" WHERE expire < …`: 56,949 deletes in 8.5 minutes of load.
   API memory grew from 106 MB idle to ~420 MB. On a long-running server memory and the
   delete rate keep growing.
3. **Bug: concurrent first Credit charge returns a 500.** Two simultaneous charges for a
   User with no Usage row both try to create it, and one fails with Prisma `P2002`
   (unique constraint). Seen as the 500s in `POST /api/projects` and
   `POST /api/projects/:id/messages`. A double-click or two tabs at the start of a Usage
   Window triggers it.
4. **Message history is the hottest read.** `GET /api/projects/:id/messages` returns the full
   history, is 3× slower than other reads (2.3k req/s, p50 21 ms), and the web app polls it
   every 1.5 s during each stream. In real sessions it is the most frequent query.
   Pagination, or ending the polling once streaming moves to SSE in Go, would cut it.
5. **Writes cost 4–6 queries.** `POST /api/projects/:id/messages` (p50 41 ms at saturation)
   checks the project, reads, updates and cleans Usage, and opens a transaction with two
   writes.
6. **Streaming is efficient once running; start-up serializes.** The gap between tokens
   never degrades, and every response was saved at 400 concurrent streams. TTFT overhead
   grows by ~1 ms per stream starting at the same instant (63 ms → 398 ms) while CPU stays
   low, which points to serial per-request start-up work (auth, history load, prompt
   assembly). A CPU profile of the chat server under a 400-stream burst is the next step if
   this matters.
7. **Unexplained:** 4 chat requests out of ~19,000 in the stress run returned 404 ("Project
   or message not found"), probably a race in the journey between deleting and streaming.
   Not reproduced in the load run.

## Caveats

- The database is local, so these figures leave out network latency. With Neon, every query
  adds a network round trip, so expect higher per-request latency and lower per-instance
  throughput.
- Windows timers have a ~15.6 ms resolution, which sets the floor for the mock's token gap
  and for event-loop delay. Compare ELU and relative changes, not absolute delay.
- Stress beyond ~10 new sessions/s is limited by Docker Desktop networking for k6. For the
  Go comparison, run k6 natively or from another machine.
- There is no explicit scale target (ADR 0004); success is judged against these numbers.

## Reproduce

See `loadtest/README.md`. Commands used:

```bash
MOCK_TTFT_JITTER_MS=0 MOCK_ITL_JITTER_MS=0 npm run servers --workspace @lambda/loadtest
npm run bench:routes --workspace @lambda/loadtest
STREAM_LEVELS=1,10,50,100,200,400 npm run bench:streams --workspace @lambda/loadtest
# restart servers with default jitter, re-seed, then:
npm run k6 --workspace @lambda/loadtest -- load RATE=2
npm run k6 --workspace @lambda/loadtest -- stress RATE=2
```
