# Run only after removing both disposable services and stopping one-off tasks.
$ErrorActionPreference = 'Stop'
$env:AWS_REGION = 'us-east-2'
$account = aws sts get-caller-identity --query Account --output text
if ($LASTEXITCODE -or !$account -or $account -ne $env:TF_VAR_account_id) { throw 'Check staging identity' }
$handoff = terraform "-chdir=$PSScriptRoot" output -json handoff | ConvertFrom-Json
if ($LASTEXITCODE -or $handoff.group -ne 'lambda-staging-trial' -or @($handoff.services.psobject.Properties | ForEach-Object Name).Count -gt 0) {
  throw 'Drain the disposable services first'
}
$group = 'lambda-staging-trial'
$cluster=(aws ecs describe-clusters --clusters lambda-staging | ConvertFrom-Json).clusters[0]
if ($LASTEXITCODE -or !$cluster -or $cluster.runningTasksCount -or $cluster.pendingTasksCount -or $cluster.activeServicesCount){throw "Cluster must be idle"}
$asg=(aws autoscaling describe-auto-scaling-groups --auto-scaling-group-names $group | ConvertFrom-Json).AutoScalingGroups[0]
if ($LASTEXITCODE -or !$asg -or $asg.MinSize -ne 0 -or $asg.MaxSize -ne 2 -or $asg.AutoScalingGroupName -ne $group){throw "Unexpected ASG"}
$ids=@($asg.Instances | Where-Object ProtectedFromScaleIn | Select-Object -ExpandProperty InstanceId)
if ($ids.Count) {
  aws autoscaling set-instance-protection --auto-scaling-group-name $group --instance-ids @ids --no-protected-from-scale-in
  if ($LASTEXITCODE) { throw "Check protections" }
}
aws autoscaling set-desired-capacity --auto-scaling-group-name $group --desired-capacity 0
if($LASTEXITCODE){throw "Could not scale in"}
