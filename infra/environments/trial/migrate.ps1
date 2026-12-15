param([switch]$Restore)
$ErrorActionPreference = 'Stop'
Push-Location $PSScriptRoot
try {
  $m = terraform output -json migration | ConvertFrom-Json
  if ($LASTEXITCODE -or $m.cluster -ne 'lambda-staging') { throw 'Missing staging outputs' }
  $task = if ($Restore) { terraform output -raw restore_task } else { $m.task }
  if (!$task -or $LASTEXITCODE -or $task.Split(':')[4] -ne (aws sts get-caller-identity --query Account --output text)) {
    throw 'Check account and migration task'
  }
  $file = New-TemporaryFile
  try {
    $m.network | ConvertTo-Json -Depth 5 | Set-Content -LiteralPath $file.FullName -Encoding utf8NoBOM
    $run = aws ecs run-task --region us-east-2 --cluster $m.cluster --launch-type FARGATE --task-definition $task --network-configuration "file://$($file.FullName)" | ConvertFrom-Json
    if ($LASTEXITCODE -or $run.failures.Count -or $run.tasks.Count -ne 1) { throw 'Migration could not start' }
    $arn = $run.tasks[0].taskArn
    aws ecs wait tasks-stopped --region us-east-2 --cluster $m.cluster --tasks $arn
    if ($LASTEXITCODE) { throw 'Check migration status before retrying' }
    $result = aws ecs describe-tasks --region us-east-2 --cluster $m.cluster --tasks $arn | ConvertFrom-Json
    if ($LASTEXITCODE -or $result.tasks.Count -ne 1 -or $result.tasks[0].containers[0].exitCode -ne 0) {
      throw "Migration failed. Inspect the private migration log for $arn"
    }
    Write-Output 'Migration exited successfully'
  } finally {
    Remove-Item -LiteralPath $file.FullName
  }
} finally { Pop-Location }
