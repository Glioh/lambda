# Agent and Chat monitoring

Open [the staging dashboard in Ohio](https://us-east-2.console.aws.amazon.com/cloudwatch/home?region=us-east-2#dashboards/dashboard/lambda-staging-harness). The dashboard stays in the private staging foundation. Access requires AWS permissions. New samples appear only while instrumented processes are running or an operator sends a local diagnostic batch. Select a range including the test window. An empty graph can mean no traffic, no worker, no recent publication or a disabled feature.

## What the graphs mean

The API and worker emit CloudWatch Embedded Metric Format JSON on stdout when `LAMBDA_METRICS_ENV` is `staging` or `production`. ECS uses its existing logs integration. The application needs no CloudWatch writer role. AWS extracts the numeric fields in namespace `Lambda/Harness`, grouped by Environment. A model name, request ID, user, chat, workspace, run, tool name or payload cannot become a metric dimension. Ordinary application logs have their own access controls. Never export raw application logs as metric events.

| Panel | Interpretation |
| --- | --- |
| Run lifecycle | Starts and idempotent replays are separate. Runs counts terminal commits. Outcomes are succeeded, failed, cancelled, incomplete, superseded and budget exhausted. Duration includes waiting for approval. |
| Provider attempts | Invocations include attempts that return an error. ProviderFailures counts runs ending with the provider error reason. Throttles counts HTTP 429 responses from OpenAI streams and semantic invocations. |
| Usage | Input and output token sums include only reported quantities. IncompleteUsage flags attempts missing either quantity. Never infer a bill from these sums. |
| Tools and approvals | Requests count model-proposed calls. Dispatch counts attempts including denial, replay and errors. Approved and Denied count committed decisions. They cannot establish an external write or exactly-once delivery. |
| Temporal | Activity attempts cover claim, step, dispatch, code, finish, reserve, settle and release. Retries are separate. ActivityErrors includes failed attempts that later recover. QueueDelay uses the initial attempt only so retry backoff does not look like queue wait. |
| Queue depth | Each agent worker samples the workflow and activity queues once per minute. Use Maximum across workers. Missing stats raise QueueSampleErrors. No worker means no sample. |
| Chat | FirstToken measures the first nonempty token accepted by the server stream. ChatDuration includes persistence. Interruptions include cancellation, failed delivery and incomplete generations. Client-side rendering and network delay need browser measurements. |

Seven latency panels display p50, p95 and p99 in milliseconds. Counters use Sum. Metrics are best effort and can be lost during a crash. The database and the benchmark verification ledger remain authoritative for effects, charges and duplicate detection. The dashboard does not measure semantic answer quality or provide per-user traces.

## Local Temporal and synthetic evidence

Publishing is opt-in. Use an isolated PostgreSQL and Temporal fixture with TEST_DATABASE_URL, TEST_TEMPORAL_ADDRESS and TEST_TEMPORAL_NAMESPACE. From the repository root in PowerShell 7, set the verified staging account guard and profile described in the [README](README.md).

```powershell
$env:PRINT_SYNTHETIC_METRICS = '1'
Push-Location apps/api
try {
  $batch = go test -count=1 -v -run '^TestWorkflowMetrics$' ./internal/durable
  if ($LASTEXITCODE) { throw 'Workflow test failed' }
} finally {
  Pop-Location
  Remove-Item Env:PRINT_SYNTHETIC_METRICS
}
$batch | ./infra/environments/staging/publish-harness.ps1
# Only once per fresh batch, if publication is intended
$batch | ./infra/environments/staging/publish-harness.ps1 -Publish
```

The script reconstructs up to 500 numeric records from an allowlist, rejects unexpected fields, caps batch size and uses a separate synthetic stream in the staging worker log group. It does not send the raw test output. Published fixture samples contribute to staging totals. Repeating an upload counts the same samples twice. Keep fixture windows separate from operational measurements. No production publishing path is included.

## Alert response and cost

The temporary monitoring root adds nine harness alarms to the eight infrastructure alarms. Each requires two consecutive one-minute breaches. Initial diagnostic thresholds are 2 seconds for Chat p95 first token, 5 seconds for p95 activity queue delay, 20 pending items in either queue, three interruptions, three tool errors, two failed runs, one provider throttle or one failed queue sample per minute. These are provisional. Missing data is treated as non-breaching because the development stack is usually offline. Delivery goes to the private SNS and SQS path only while monitoring is deployed.

When delay and backlog rise together, check worker availability, database pool pressure and retries. When invocation failures or throttles rise, check the upstream status and rate limits before increasing concurrency. If dispatch errors rise, check approvals, policy denials and unknown effects before retrying any write. For stream interruptions inspect target health, deployment timing and cancellation. Do not log prompts or signed capabilities for diagnosis.

Each active custom metric, log ingestion, query, dashboard and alarm may incur charges. One fixed dimension limits series growth. Keep production disabled, stop test publishers after the run and remove the temporary monitoring stack. Never use an estimated Cost Explorer zero as proof of no charges.
