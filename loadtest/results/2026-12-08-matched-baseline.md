# Go vs TypeScript: restored baseline harness (2026-12-08)

This run supersedes the cutover probe for performance comparisons. The cutover probe
used an in-process Go client, fixed histories and staggered stream starts. Those results
were useful smoke evidence but did not reproduce GO-01's complete workload.

## Plan and method

1. Read the baseline report and raw output; recover its scripts from `a6764d1`.
2. Reuse autocannon 8, the Node synchronized-stream probe and k6 2.4.0.
3. Adapt transport contracts to canonical Chat IDs, lowercase roles, content fields,
   automatic titles and ready Attachment IDs; preserve stage timings and probabilities.
4. Run routes with fifty connections, twenty seconds per route; run stream bursts at
   1, 10, 50, 100, 200 and 400, checking persisted complete answers after each burst.
5. Reseed and run the original full RATE=2 load/stress schedules, natural think times,
   polling every 1.5 seconds and mock jitter. Capture process CPU/RSS and query statistics.

Environment: the original Windows/i7-13700F host, Node 24.13.0, Go 1.27.4 and separate
PostgreSQL 17 on port 55432 with pg_stat_statements. Identity injection exists only in
the test executable. No paid inference, real WorkOS, development User data or R2 is used.
The mock runs in a separate process, so API CPU measurements exclude its CPU.
The fixture contains 500 Pro Users, 3,251 Workspaces and 67,536 Messages. Project counts
are distributed from 1 to 12 per User, history sizes from 2 to 40, user text from 20 to
600 characters and assistant text from 200 to 3,000, matching the old seed distributions.
The original randomized fixture had approximately 3,300 Workspaces and 69,000 Messages.

## Routes

Same autocannon configuration as the original. Successful throughput uses the counted
2xx responses divided by twenty seconds, excluding rejected paid actions.

| Route                             | TypeScript req/s | Go attempted req/s | Go successful req/s | Successful ratio | TS p99 ms | Go p99 ms | Go 429 |
| --------------------------------- | ---------------: | -----------------: | ------------------: | ---------------: | --------: | --------: | -----: |
| `GET /api/health`                 |           38,126 |             34,704 |              34,704 |            0.91x |         2 |         3 |      0 |
| `GET /api/projects`               |            7,456 |             10,976 |              10,976 |            1.47x |        11 |         7 |      0 |
| `GET /api/projects/:id`           |            7,240 |             10,522 |              10,521 |            1.45x |        11 |         8 |      0 |
| `GET /api/projects/:id/messages`  |            2,272 |              6,469 |               6,468 |            2.85x |        29 |        15 |      0 |
| `GET /api/usage`                  |            7,067 |             11,311 |              11,311 |            1.60x |        11 |         9 |      0 |
| `PATCH /api/projects/:id`         |            5,238 |              8,670 |               8,670 |            1.66x |        15 |         8 |      0 |
| `POST /api/projects/:id/messages` |            1,142 |              2,532 |               2,414 |            2.11x |        79 |        29 |  2,348 |
| `POST /api/projects`              |            1,755 |              3,159 |               2,500 |            1.42x |        42 |        27 | 13,174 |

No Go route returned 500. The health run recorded one connection error; other route runs
recorded none. Paid sends/starts can exceed the fixture's 50,000-Credit allowance in
20 seconds, unlike the slower baseline. The 429s are preserved in the primary result;
they are not counted as successful throughput and no Credit resets occur during a stage.

CPU is not uniformly lower. Go health used about 262% CPU versus 95% for Fastify,
while serving fewer requests; Go's history reads used about 613% versus 445% but served
2.85 times as many requests. Go is a multicore process, so CPU above 100% is expected.

Raw: `raw/routes-2026-12-08T21-16-33-420Z.json`.

## Synchronized streams

The original Node probe prepares Chats in batches of twenty, then starts all streams
together using Promise.all. Jitter is off, mock TTFT is 300 ms and token gaps are 20 ms,
with 80-320 tokens. Go generates titles concurrently and joins them before DONE;
the old pipeline deferred title work. This changes provider pressure and final duration.

| Streams | TS TTFT p50 ms | Go TTFT p50 ms | TS TTFT p99 ms | Go TTFT p99 ms | Go token gap p50 ms | Go failures | Complete answers saved |
| ------: | -------------: | -------------: | -------------: | -------------: | ------------------: | ----------: | ---------------------: |
|       1 |         362.55 |         306.09 |         362.55 |         306.09 |               20.33 |           0 |                    1/1 |
|      10 |         343.55 |          307.8 |         359.47 |         308.74 |               20.32 |           0 |                  10/10 |
|      50 |         386.22 |         313.86 |          397.6 |         322.75 |               20.36 |           0 |                  50/50 |
|     100 |         442.01 |         328.96 |         443.96 |         341.42 |               20.42 |           0 |                100/100 |
|     200 |         536.32 |         343.34 |         553.74 |         367.46 |                20.5 |           0 |                200/200 |
|     400 |         698.35 |         382.39 |         747.15 |         431.74 |                20.5 |           0 |                400/400 |

Corrected raw run: `raw/go-streams-2026-12-08T21-44-52-202Z.json`.
Go token gaps near 20 ms versus the original 31 ms primarily reflect Go vs Node mock
timers on Windows; this is not solely an API architecture improvement.

### Failed local-endpoint runs and control

The first localhost run had 96 provider errors at 400 streams (304 complete answers).
A diagnostic repeat had 249 errors (151 complete answers). Both failed runs are retained:
`raw/go-streams-2026-12-08T21-19-08-611Z.json` and
`raw/go-streams-2026-12-08T21-43-06-016Z.json`.

The diagnostic collector captured `dial tcp [::1]:4200: connectex: ... actively refused`.
The mock was bound to `127.0.0.1:4200`. Setting the test model endpoint explicitly to
`http://127.0.0.1:4200/v1`, then rerunning the entire synchronized suite, produced zero
failures and 400/400 saved answers. Error evidence is in `raw/go-burst-diagnostic-errors.json`;
the corrected collector is in `raw/go-ipv4-burst-diagnostic.json`. This is a local address-family
configuration finding; no provider retry or production code change was introduced.
The session profiles ran before this endpoint correction and collected no provider errors.

## Session results

Both full profiles passed their thresholds with zero interrupted sessions. They preserve
RATE=2, stage durations, natural think times and per-session action probabilities.

| Profile | Sessions TS / Go | Requests TS / Go | API p50 TS / Go ms | API p95 TS / Go ms | API p99 TS / Go ms | API failures TS / Go | Stream failures TS / Go |
| ------- | ---------------: | ---------------: | -----------------: | -----------------: | -----------------: | -------------------: | ----------------------: |
| load    |        689 / 689 |  27,139 / 23,750 |        2.41 / 1.50 |        7.74 / 4.55 |      313.55 / 5.67 |                0 / 0 |                  30 / 2 |
| stress  |    2,819 / 2,819 | 118,083 / 97,029 |        2.70 / 1.52 |        8.61 / 5.48 |     303.32 / 35.24 |               30 / 1 |                587 / 36 |

Go load delivered 2,170 streams: 2,168 with no error event and 2 with an error event.
The original load had 2,229 stream attempts and 30 failed connections. The Go load
instrumentation did not classify its two SSE errors; their causes remain unconfirmed.
Go stress delivered 8,880 streams; all 36 SSE errors were explicitly `superseded`.
The shared fixture intentionally lets simulated sessions mutate the same seeded Chats.
Go invalidates older generations rather than saving stale answers; these superseded
responses are distinct from provider failures. No provider errors were collected during
either session profile. The one ordinary failed stress API request is not classified by
the original poll runner and is retained as an unattributed HTTP failure.

API p99 is not an equivalent endpoint mix: the old metric included a separate blocking
generate-title request (~300 ms); Go moves that work inside SSE. Go also sends fewer
polls because its mock streams are shorter. Do not interpret fewer total requests as
lower capacity, or the p99 reduction as a direct per-endpoint speedup.

| Profile | Combined API CPU TS / Go | End RSS TS / Go MB | Go peak RSS MB | End Go goroutines |
| ------- | -----------------------: | -----------------: | -------------: | ----------------: |
| load    |          20.64% / 10.36% |       682.8 / 81.1 |           85.6 |                11 |
| stress  |          56.35% / 41.45% |      750.8 / 277.8 |          313.6 |                11 |

The TypeScript columns sum the separate API and chat processes; Go is one process.
The mock is excluded from both. Go memory includes in-memory Attachment fixture bytes,
which production stores in R2; this is a benchmark measurement, not a production sizing
estimate. No 30-minute soak or statistical confidence interval is claimed.

### Database

The hottest Go history read averaged 0.082 ms during load and 0.091 ms during stress.
The canonical User lookup averaged 0.017 ms and 0.016 ms respectively. These remain
sub-millisecond local queries; CPU/network/application semantics dominate end-to-end
latency. The old repeated expired-Usage delete/timer architecture is absent. Each
`go-server-*` JSON contains the final fifteen-query pg_stat_statements report and
10-second process samples. Separate route/stream query snapshots are also retained.

## Comparison limits

The workload follows the original scripts; it is not identical API behavior. Go has
atomic generation claims, canonical User/Chat identities, paginated lists, stronger
persistence and automatic titles. Synthetic image fixtures match the old 150,008-byte
payload and dimensions but exclude R2/decoder latency. The original fixture was itself
synthetic image data. Both runs bypass real identity verification and use a mock model.

One run per profile matches the original methodology; there are no confidence intervals.
k6 runs through Docker Desktop as before, so connection timeouts must be separated from
application response failures. Go has no Node event-loop utilization metric; it is omitted.
