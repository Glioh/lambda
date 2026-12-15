# Private staging evidence, 2026-12-15

Ohio, temporary owner credentials, synthetic data only. No public ingress. The [operator guide](PRIVATE-TRIAL.md) describes the boundaries of this test.

## AWS results

| Reviewed operation | Observed result |
| --- | --- |
| Trial database, then private compute and network | 2 and 35 additions. Encrypted private PostgreSQL 17.12, seven private interface endpoints and restricted S3 layer gateway |
| Task definitions and scoped password lookup | 6 additions. Fargate migration exited 0 with verified database TLS |
| Web, API, snapshot, copy and restore task | 5 additions. Fargate web steady, EC2 API healthy, internal target healthy. Managed capacity rose from zero to two hosts |
| Temporary relay | 12 additions. Loopback homepage 200, anonymous projects, usage and chat messages 401, engineering operations 404. Session closed and 12 resources removed |
| Database recovery | Snapshot 2m42s, private encrypted restore 10m30s. Confirmed copy hostname in task definition and successful migration exit on the copy |
| Monitoring | 13 additions. Eight alarms, dashboard and private SNS to encrypted SQS delivery verified with a synthetic alarm transition. Clean second plan. All 13 removed |
| Scaling and host metrics | 7 additions and one in-place change. No replacement. Full trial plan with both switches true returned exit 0 |
| Staging | Enabled Container Insights in place. Second plan returned exit 0 |
| Teardown | Removed 9 service and scaling resources, then 46 remaining trial resources. All three disposable states empty. Private foundation inventory passed and staging plan returned exit 0 |

ECR release `ad6fe31409d83c97edb49f9fdd5b64a7d7aee09a` resolved to immutable image digests. WorkOS returned a matching verified account. The offline deployment used disabled identity settings. A real interactive callback and an authenticated AWS Chat stream remain unverified.

The existing private R2 bucket passed a unique signed PUT, HEAD, authenticated GET, signed GET with private immutable caching and cleanup. Browser PUT preflight passed from http://localhost:3000 and failed with 403 from port 13000. No bucket settings changed. Database-backed tests covered attachment owner isolation, stream cancellation, foreign observer denial, replay after Last-Event-ID and cursor reset.

## Local performance

Replayed [the mixed soak](../docs/research/agent-harness-ah8-mixed-soak.md) with isolated PostgreSQL and local Temporal, Go 1.27.4 on Windows amd64, 24 logical CPUs. The run recorded source 30d6a69. This is a service-level fixture with simulated model delays and no paid model requests. There was concurrent deployment work on the host. The AWS API used a different pool limit. Do not use these results to size production.

| Mixed workload | Users | Operations | Ops/s | p95 ms | p99 ms |
| --- | ---: | ---: | ---: | ---: | ---: |
| Chat | 30 | 10800 | 5.99 | 1938.80 | 2195.92 |
| Request-owned agent | 10 | 3600 | 2.00 | 506.03 | 1222.44 |
| Durable agent | 10 | 3600 | 2.00 | 873.03 | 3390.36 |

The 1802.54-second mixed phase had zero operation errors and 15 alternating graceful and forced worker restarts. The two 120-second controls produced a mean Chat p95 of 1930.98 ms. Mixed p95 increased 0.41% and p99 increased 13.28%. First token p95 was 309.94 ms and p99 was 348.33 ms. The longest durable operation took 10.77 seconds. All eight analyzer gates passed. There were 120 consumed, 120 denied and 120 expired approvals, 120 distinct writes and zero repeated backend calls. No publication violations or unresolved runs were observed.

Across 61 mixed samples the test pool reached 24 connections and PostgreSQL reached 35 connections. Mixed pool wait was not captured. Separately, 50 synchronized quiet observers polling every 500 ms completed 3000 projections in 30.005 seconds with 6000 pool acquisitions and 7.528 aggregate seconds waiting on an empty pool. Projection p95 was 10.19 ms and p99 was 16.10 ms. This excludes HTTP setup and sockets. Reproduce with `RUN_QUIET_OBSERVERS=1` and `go test ./internal/durable -run TestQuietObserverPressure -count=1 -v` from apps/api using disposable TEST_DATABASE_URL, TEST_TEMPORAL_ADDRESS and TEST_TEMPORAL_NAMESPACE. The separate PostgreSQL-backed Temporal restart, committed-step replay and historical replay tests passed.

## Costs and outstanding validation

Using Ohio on-demand rates, the trial's modeled peak hourly subtotal is approximately $0.22 for two t3.small, a relay, two micro databases, nine endpoint interfaces, one internal ALB and two quarter-vCPU Fargate tasks. Billing minimums, storage, monitoring, secrets, data, transient tasks and earlier runs are additional. This is not a bill. State versions, private images and logs have continuing storage costs. Review delayed billing and remove unused versions through an approved retention policy.

A production baseline of two m6i.large at $0.096/hour each, Multi-AZ db.m6g.large at $0.318/hour and 14 endpoint interfaces at $0.01/hour totals **$474.50 per 730 hours** before disks, ALB, Fargate, storage, telemetry, egress or any scaling. Compute and database rates came from the AWS Price List API. The production baseline is outside the $20 trial budget and was never applied.

Before a connected release, test a real owner callback, signed browser upload through finalization, sustained SSE across the entire proxy path, independent worker scaling, task replacement under burst traffic and application metrics for first-token latency, interruptions, throttling and backlog. Verify private egress and restrict the database login first. The local soak does not cover these AWS-path checks.
