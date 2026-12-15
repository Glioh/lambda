# Start one four-minute burst test. Rolling replacement is a separate operator action.
$ErrorActionPreference = 'Stop'
$env:AWS_REGION = 'us-east-2'
$p = terraform "-chdir=$PSScriptRoot" output -json probe | ConvertFrom-Json
if ($LASTEXITCODE -or $p.cluster -ne 'lambda-staging' -or !$p.task) { throw 'Missing trial probe' }
$id = aws sts get-caller-identity --query Account --output text
if ($LASTEXITCODE -or !$id -or $id -ne $env:TF_VAR_account_id -or $p.task.Split(':')[4] -ne $id) { throw 'Check staging identity' }
$service = 'lambda-staging-trial-api'
$s = (aws ecs describe-services --cluster $p.cluster --services $service | ConvertFrom-Json).services[0]
if ($LASTEXITCODE -or !$s.runningCount -or $s.deployments.Count -ne 1 -or $s.deployments[0].rolloutState -ne 'COMPLETED') { throw 'Wait for the API to stabilize' }
$file = New-TemporaryFile
try {
  $p.network | ConvertTo-Json -Depth 6 | Set-Content $file -Encoding utf8NoBOM
  $run = aws ecs run-task --cluster $p.cluster --launch-type FARGATE --task-definition $p.task --network-configuration "file://$($file.FullName)" | ConvertFrom-Json
  if ($LASTEXITCODE -or $run.tasks.Count -ne 1) { throw 'Probe failed to start' }
  $arn = $run.tasks[0].taskArn
  $stream = "trial/probe/$($arn.Split('/')[-1])"
  Write-Output "Watch /lambda/staging/web stream $stream"
  aws ecs wait tasks-stopped --cluster $p.cluster --tasks $arn
  if ($LASTEXITCODE) { throw 'Check probe task state' }
  $task = (aws ecs describe-tasks --cluster $p.cluster --tasks $arn | ConvertFrom-Json).tasks[0]
  if ($LASTEXITCODE -or !$task) { throw 'Missing probe result' }
  $events = aws logs get-log-events --log-group-name /lambda/staging/web --log-stream-name $stream --query 'events[].message' --output json | ConvertFrom-Json
  if ($LASTEXITCODE -or !$events) { throw 'Check probe logs' }
  $summary = $events[-1] | ConvertFrom-Json
  $summary | Select-Object requests,errors,p95ms,p99ms,elapsedMs
  if ($task.containers[0].exitCode -ne 0 -or $summary.requests -ne 2400 -or $summary.errors -ne 0) { throw 'Probe failed' }
} finally { Remove-Item -LiteralPath $file.FullName }
