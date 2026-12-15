# Read-only checks for the isolated, pre-compute staging foundation.
$ErrorActionPreference = 'Stop'

function Get-StagingInventory {
    param([string]$Operation, [string]$Filter)
    $json = aws ec2 $Operation --region us-east-2 --filters $Filter --output json --no-cli-pager
    if ($LASTEXITCODE -ne 0) { throw "AWS inventory failed for $Operation" }
    return $json | ConvertFrom-Json
}

$account = aws sts get-caller-identity --region us-east-2 --query Account --output text
if ($LASTEXITCODE -ne 0 -or !$account -or $account -ne $env:TF_VAR_account_id) {
    throw 'Unexpected staging identity'
}
$network = terraform "-chdir=$PSScriptRoot" output -json network | ConvertFrom-Json
if ($LASTEXITCODE -ne 0 -or !$network.vpc_id) { throw 'Missing staging VPC output' }
$filter = "Name=vpc-id,Values=$($network.vpc_id)"
$subnets = (Get-StagingInventory describe-subnets $filter).Subnets
if ($subnets.Count -ne 4 -or ($subnets | Where-Object { $_.MapPublicIpOnLaunch -or $_.AssignIpv6AddressOnCreation })) {
    throw 'Unexpected subnet count or automatic public addressing'
}
$gateways = Get-StagingInventory describe-internet-gateways "Name=attachment.vpc-id,Values=$($network.vpc_id)"
if ($gateways.InternetGateways.Count) { throw 'Internet gateway attached' }
$tables = (Get-StagingInventory describe-route-tables $filter).RouteTables
if ($tables.Count -ne 5 -or ($tables.Routes | Where-Object { $_.GatewayId -ne 'local' })) {
    throw 'Expected only local routes in the main and four subnet route tables'
}

$groups = (Get-StagingInventory describe-security-groups $filter).SecurityGroups
$names = @{}
foreach ($group in $groups) { $names[$group.GroupId] = $group.GroupName -replace '^lambda-staging-', '' }
if (Compare-Object @('default', 'web', 'api', 'worker', 'migrate', 'db') @($names.Values)) {
    throw 'Unexpected security groups'
}
$expected = @('web>api:4000', 'api>db:5432', 'worker>db:5432', 'migrate>db:5432')
foreach ($direction in 'IpPermissions', 'IpPermissionsEgress') {
    $actual = foreach ($group in $groups) {
        foreach ($rule in $group.$direction) {
            if ($rule.IpProtocol -ne 'tcp' -or $rule.FromPort -ne $rule.ToPort -or
                $rule.IpRanges.Count -or $rule.Ipv6Ranges.Count -or $rule.PrefixListIds.Count) {
                throw "Unexpected network rule on $($group.GroupName)"
            }
            # EC2 may group multiple sources for the same port in a single permission.
            foreach ($peer in $rule.UserIdGroupPairs) {
                $from, $to = $names[$peer.GroupId], $names[$group.GroupId]
                if ($direction -eq 'IpPermissionsEgress') { $from, $to = $to, $from }
                "$from>$($to):$($rule.FromPort)"
            }
        }
    }
    if (Compare-Object $expected @($actual)) { throw "Unexpected $direction connections" }
}
Write-Output 'Private staging checks passed. Only the four expected internal connections are configured.'
