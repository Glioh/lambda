# Pipe opt-in local harness EMF output to this script using PowerShell 7.
# Rebuild each record from fixed numeric fields. Never forward raw stdout.
param(
  [Parameter(Mandatory, ValueFromPipeline)][AllowEmptyString()][string]$Line,
  [switch]$Publish
)
begin {
  $ErrorActionPreference = 'Stop'
  $counts = 'Starts ReplayedStarts Runs Succeeded Failed Incomplete Cancelled BudgetExhausted Superseded Invocations InvocationErrors ProviderFailures Throttles IncompleteUsage InputTokens OutputTokens ToolRequests ToolDispatches ToolErrors Approved Denied Activities ActivityRetries ActivityErrors QueueSampleErrors ChatStreams Interruptions WorkflowBacklog ActivityBacklog'.Split(' ')
  $times = 'RunDuration ModelDuration ToolDuration QueueDelay ActivityDuration ChatDuration FirstToken'.Split(' ')
  $events = [Collections.Generic.List[object]]::new()
  $now = [DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds()
}
process {
  if ($Line -match '(\{.*\})\s*$') {
    try { $record = $Matches[1] | ConvertFrom-Json -AsHashtable -Depth 12 } catch { return }
    if ($record.Environment -cne 'staging' -or $record._aws.CloudWatchMetrics[0].Namespace -cne 'Lambda/Harness') { return }
    $at = $record._aws.Timestamp
    if ($at -isnot [long] -or $at -lt $now - 3600000 -or $at -gt $now + 300000) { throw 'Outside the current test window' }
    $doc = @{Environment='staging'}
    $definitions = foreach ($name in $counts + $times) {
      if (!$record.ContainsKey($name)) { continue }
      $value = $record[$name]
      if (($value -isnot [long] -and $value -isnot [double]) -or ![double]::IsFinite($value) -or $value -lt 0) { throw 'Invalid measurement' }
      $doc[$name] = $value
      @{Name=$name; Unit=$(if ($times -contains $name) {'Milliseconds'} else {'Count'})}
    }
    if (!$definitions -or $record.Count -ne $doc.Count + 1) { throw 'Unexpected metric fields' }
    $doc._aws = @{Timestamp=$at;CloudWatchMetrics=@(@{Namespace='Lambda/Harness';Dimensions=, @('Environment');Metrics=@($definitions)})}
    $events.Add(@{timestamp=$at;message=($doc | ConvertTo-Json -Compress -Depth 10)})
    if ($events.Count -gt 500) { throw 'Limit each diagnostic upload to 500 records' }
  }
}
end {
  if (!$events.Count) { throw 'No staging harness events found' }
  if (!$Publish) { Write-Output "Validated $($events.Count) measurements. Dry run only."; return }
  $id = aws sts get-caller-identity --region us-east-2 --query Account --output text
  if ($LASTEXITCODE -or !$id -or $id -ne $env:TF_VAR_account_id) { throw 'Verify staging identity' }
  $argsAWS = @('--region','us-east-2','--log-group-name','/lambda/staging/worker','--log-stream-name',"synthetic/issue124/$([guid]::NewGuid())")
  $file = New-TemporaryFile
  try {
    ConvertTo-Json -InputObject @($events | Sort-Object timestamp) -Depth 5 -Compress | Set-Content $file -Encoding utf8NoBOM
    if ((Get-Item $file).Length -gt 950000) { throw 'Diagnostic batch too large' }
    aws logs create-log-stream @argsAWS
    if ($LASTEXITCODE) { throw 'Cannot create diagnostic stream' }
    $reply = aws logs put-log-events @argsAWS --log-events "file://$($file.FullName)" --output json | ConvertFrom-Json
    if ($LASTEXITCODE -or $reply.rejectedLogEventsInfo) { throw 'Check CloudWatch ingestion before retrying' }
    Write-Output "Sent $($events.Count) staging measurements."
  } finally { Remove-Item -LiteralPath $file.FullName }
}
