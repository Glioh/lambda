# Run from PowerShell 7 with initialized staging and disposable backends.
param([string[]]$TrialVolumeIds = @())
$ErrorActionPreference = 'Stop'
$env:AWS_REGION = 'us-east-2'
& "$PSScriptRoot/../staging/verify-private.ps1"

foreach ($root in 'trial', 'tunnel', 'monitoring') {
  $resources = terraform "-chdir=$PSScriptRoot/../$root" state list
  if ($LASTEXITCODE -or $resources) { throw "Check $root state before declaring cleanup complete" }
}

function Get-TrialInventory {
  param([string[]]$Arguments)
  $result = aws @Arguments --region us-east-2 --output json --no-cli-pager
  if ($LASTEXITCODE -or !$result) { throw "Cannot verify $($Arguments[1])" }
  $result | ConvertFrom-Json
}

$network = terraform "-chdir=$PSScriptRoot/../staging" output -json network | ConvertFrom-Json
if ($LASTEXITCODE -or !$network.vpc_id) { throw 'Missing staging network' }
$filter = "Name=vpc-id,Values=$($network.vpc_id)"
$cluster = (Get-TrialInventory @('ecs','describe-clusters','--clusters','lambda-staging')).clusters[0]
if (!$cluster -or $cluster.activeServicesCount -or $cluster.pendingTasksCount -or
    $cluster.runningTasksCount -or $cluster.registeredContainerInstancesCount) { throw 'Check staging ECS cluster' }
$remaining = [ordered]@{
  hosts = (Get-TrialInventory @('ec2','describe-instances','--filters',$filter,'Name=instance-state-name,Values=pending,running,stopping,stopped,shutting-down')).Reservations
  endpoints = (Get-TrialInventory @('ec2','describe-vpc-endpoints','--filters',$filter)).VpcEndpoints | Where-Object State -ne 'deleted'
  interfaces = (Get-TrialInventory @('ec2','describe-network-interfaces','--filters',$filter)).NetworkInterfaces
  loadBalancers = (Get-TrialInventory @('elbv2','describe-load-balancers')).LoadBalancers | Where-Object VpcId -eq $network.vpc_id
  groups = (Get-TrialInventory @('autoscaling','describe-auto-scaling-groups','--auto-scaling-group-names','lambda-staging-trial')).AutoScalingGroups
  databases = (Get-TrialInventory @('rds','describe-db-instances')).DBInstances | Where-Object DBInstanceIdentifier -like 'lambda-staging-trial*'
  snapshots = (Get-TrialInventory @('rds','describe-db-snapshots')).DBSnapshots | Where-Object DBInstanceIdentifier -like 'lambda-staging-trial*'
  alarms = (Get-TrialInventory @('cloudwatch','describe-alarms','--alarm-name-prefix','lambda-staging-trial-')).MetricAlarms
}
if ($TrialVolumeIds.Count) {
  $remaining.volumes = (Get-TrialInventory @('ec2','describe-volumes','--filters',"Name=volume-id,Values=$($TrialVolumeIds -join ',')")).Volumes
} else {
  Write-Warning 'No trial disk IDs supplied. Verify retained disks separately.'
}
$found = @($remaining.Keys | Where-Object { $remaining[$_] })
if ($found.Count) { throw "Recheck remaining inventory after AWS cleanup finishes ($($found -join ', '))" }
Write-Output 'Disposable states empty. Staging cluster idle and checked trial inventory clear.'
