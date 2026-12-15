# AWS staging foundation

First slice of [#124](https://github.com/Glioh/lambda/issues/124). Plan only. The staging root targets Ohio (`us-east-2`) and expects an independently verified account ID. Credentials come from the local AWS session. Never commit the account input, credentials, state, or plan files.

The VPC has two application and two database subnets, each with a local-only route table. There is no internet path. The ECS cluster and four immutable ECR repositories are empty. This configuration cannot serve traffic yet.

## Verify in PowerShell

From the repository root, with Terraform 1.17.x and a current AWS CLI session:

```powershell
$env:AWS_PROFILE = 'default'
$env:AWS_REGION = 'us-east-2'
$env:TF_VAR_account_id = Read-Host 'Expected 12-digit staging account ID'
aws sts get-caller-identity --query Account --output text
terraform -chdir=infra/environments/staging init
terraform fmt -check -recursive infra
terraform -chdir=infra/environments/staging validate
terraform -chdir=infra/environments/staging test
terraform -chdir=infra/modules/network init
terraform -chdir=infra/modules/network test
terraform -chdir=infra/environments/staging plan -input=false
```

The mock tests use no AWS credentials. The live plan checks the session against the expected account. With empty state expect 18 additions, no changes and no deletions.

## Spending and next steps

The staging budget is **USD 20 total**. This is a planning constraint, not a billing cap enforced by Terraform. Do not apply this local-state preview. Bootstrap encrypted, versioned S3 state with locking before provisioning. Keep application files on R2.

Before adding paid services, estimate the entire run including storage, networking, public IPv4, logging and teardown. Set an expiry, assign cleanup ownership and check for retained resources. A budget alert alone cannot stop spending. Compute, RDS, load balancers, egress, CloudFront, WAF, CloudWatch, runtime permissions and live acceptance testing remain open. Deployment automation belongs to [#125](https://github.com/Glioh/lambda/issues/125).
