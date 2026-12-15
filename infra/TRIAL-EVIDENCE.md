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

## Second trial and agent telemetry

Release `46a12335346bf77483ac363ae6bfaf963a1e8fcd` supplied the web, API, migration and worker images. ECR basic scans completed for all four linux/amd64 platform manifests with zero reported OS findings. This scan does not cover every application dependency. The trial used local Temporal and no paid model calls.

- Terraform added four database and credential resources, then 42 network, compute and task resources. The private migration task exited 0 and logged completion at 10:35 UTC. The API now uses its own restricted login. Local PostgreSQL checks allowed data reads and rejected DDL, TRUNCATE and migration history changes. Only the migration task receives the administrator credential.
- The persistent [harness dashboard](HARNESS.md) has 14 panels. The disposable monitoring plan added 22 resources including 17 alarms. A synthetic queue delay alarm reached the private SQS queue through SNS and was reset. Both dashboard and monitoring plans converged.
- A scripted local workflow using PostgreSQL and Temporal produced 14 validated metric records. After opt-in publication to a synthetic staging log stream, CloudWatch returned one terminal run, two invocations, two tool dispatches, seven activity attempts, zero sampled activity backlog and a 231.86 ms run duration. Repeated finalization did not double-count the result. A record containing a prompt field failed validation. These samples demonstrate ingestion from a local fixture. The disconnected AWS trial runs no agent worker.

### Rolling replacement under burst traffic

Terraform added nine service and scaling resources. ECS registered two EC2 hosts across us-east-2a and us-east-2b. The private API target became healthy and the Fargate web service stabilized. The host capacity alarm reached the private queue when both hosts were in service.

From 10:39:50 to 10:43:44 UTC, a Fargate probe sent 48 bursts of 50 concurrent requests through the internal ALB. All 1,200 health checks returned 200 and all 1,200 anonymous project requests returned 401. There were **zero unexpected responses or transport failures**. Combined p95 was 207.83 ms and p99 was 395.10 ms over 235.10 seconds (10.21 requests per second averaged across pauses). This includes client overhead. It measures neither authenticated traffic nor sustained capacity.

After the first successful burst, ECS replaced the API task on the same revision. The replacement started at 10:40:44 UTC. Both targets were healthy before the original drained. Only the replacement remained registered and healthy at the end of the probe. The original stopped at 10:44:00 UTC. Host IDs stayed unchanged. A full serving plan returned exit 0.

### Teardown

Terraform removed 22 monitoring resources, nine service and scaling resources and 46 trial resources. All three disposable states were empty. The first inventory check caught a lingering automated RDS snapshot. AWS removed it asynchronously. The repeat check passed with zero trial hosts, attached or retained trial disks, databases, snapshots, endpoints, network interfaces, load balancers, scaling groups or trial alarms. The cluster was idle, the foundation privacy check passed and the staging plan returned exit 0. The harness dashboard remains available. Cost Explorer still showed provisional estimates for both days at the time of testing.

## Temporary outbound connection

The [relay preflight](PRIVATE-TRIAL.md) used 14 trial resources and 12 temporary tunnel resources. Only the relay had a public IPv4 address. The other five route tables in the staging VPC retained local routes only. The relay had no internet-facing ingress rules. The private Session Manager probe had no public address and the local listener bound only to 127.0.0.1. The tunnel plan converged.

- The relay verified TLS to both allowed destinations and denied three invalid destinations. An independent request for an unrelated internet host received CONNECT 403. A TLS handshake with a different server name from the permitted CONNECT host was closed.
- Node through the loopback tunnel fetched WorkOS signing keys and verified the configured owner using the live API (HTTP 200). This does not test an interactive callback.
- The exact R2 bucket accepted a localhost:3000 PUT preflight with HTTP 204 and the expected allowed headers. No storage key was available during this run. The previous direct signed round trip remains separate evidence.
- No web or API service, database or worker was needed for this network test. Only the normal AWS CLI session and local WorkOS configuration were used. No application secret was placed on either instance.
- Terraform removed all 26 resources. Both recorded volumes were gone, the disposable states were empty, private network and inventory checks passed and the staging plan returned exit 0.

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

Before a connected release, test a real owner callback, signed browser upload through finalization, sustained SSE across the entire proxy path, independent worker scaling and live application measurements for first-token latency, interruptions, throttling and backlog. Repeat the relay checks from the actual ECS tasks with the two provider secrets configured. The production configuration covers the private foundation and remains incomplete for public edge and application delivery. The local soak does not cover these AWS-path checks.
