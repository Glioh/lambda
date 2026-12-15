# AWS staging foundation

Staging for [#124](https://github.com/Glioh/lambda/issues/124) targets Ohio (`us-east-2`). Credentials come from the local AWS session. Never commit the account input, credentials, state, or plan files.

The private S3 backend, four ECR repositories, empty ECS cluster and isolated VPC are provisioned. Bootstrap and application infrastructure have separate state keys and native S3 lock files. Review full plans for subsequent deployments.

## Images and execution

The web, API, worker and migration workloads each have an ECS execution role for private ECR pulls and writing to their own CloudWatch log group under `/lambda/staging/`. Log retention is seven days. Use the `execution` Terraform output when defining tasks. These roles have no access to application secrets, Session Manager or Terraform state. Leave task roles unset until application code requires AWS access.

Use the full source commit as the immutable image tag. Review the ECR scan for each Linux amd64 image and select the verified digest for task definitions. Never select the local mock model for staging. ECR basic scanning covers OS packages only. Keep unapproved images out of task definitions and check image storage before publishing additional builds.

## Private development only

This environment has no public site, public load balancer, CloudFront distribution, internet gateway or SSH access. Each of two Ohio zones has an application subnet and a database subnet with local routes only. The default security group has no rules. The only permitted service connections are web to API on TCP 4000 and API, worker and migration tasks to PostgreSQL on TCP 5432. No inbound rule reaches the web tier.

Session Manager forwarding is **not enabled**. Before enabling it, verify a dedicated developer identity and who can assume it, restrict the target and port, test denial for another identity, and keep WorkOS sign-in restricted to the owner. An assumed role alone does not prove exclusive access. Plan private connectivity for Systems Manager, container pulls, logs and external providers before starting tasks. Do not open public ingress as a fallback.

## Verify in PowerShell

From the repository root, with Terraform 1.17.x and a current AWS CLI session:

```powershell
$env:AWS_PROFILE = 'default'
$env:AWS_REGION = 'us-east-2'
$env:TF_VAR_account_id = Read-Host 'Expected 12-digit staging account ID'
if ((aws sts get-caller-identity --query Account --output text) -ne $env:TF_VAR_account_id) {
    throw 'Unexpected AWS account or session unavailable'
}
$bucket = "lambda-staging-tfstate-$env:TF_VAR_account_id-us-east-2"
terraform -chdir=infra/bootstrap init "-backend-config=bucket=$bucket"
terraform -chdir=infra/environments/staging init "-backend-config=bucket=$bucket"
terraform fmt -check -recursive infra
terraform -chdir=infra/bootstrap validate
terraform -chdir=infra/bootstrap test
terraform -chdir=infra/bootstrap plan -input=false
terraform -chdir=infra/environments/staging validate
terraform -chdir=infra/environments/staging test
terraform -chdir=infra/modules/network init
terraform -chdir=infra/modules/network test
terraform -chdir=infra/environments/staging plan -input=false
./infra/environments/staging/verify-private.ps1
```

The mock tests need no credentials. For offline tests in a fresh checkout, use `init -backend=false` instead of connecting to S3 and skip the live plans. A live bootstrap plan should have no changes. Stop if a plan unexpectedly proposes replacing the bucket or recreating existing repositories.

## Backend lifecycle

For an entirely new staging account only, first check that the state bucket does not exist. Copy the bootstrap root's `main.tf` and provider lock file into a private temporary directory. Initialize Terraform there, review a saved local plan and apply it. Verify public access blocking, HTTPS enforcement, versioning and encryption. Copy `backend.tf` into that directory and run `terraform init -migrate-state "-backend-config=bucket=$bucket"` there. Verify the remote state and no-change bootstrap plan from the repository before removing local state and backups. Do not repeat this process for an existing bucket.

Limit each deployment role to its state key and corresponding `.tflock` object. Keep bootstrap permissions separate. Never disable locking to bypass contention. For recovery, stop writers, confirm the correct account and state key, preserve the current version, inspect the selected earlier S3 version, then restore it as a new version. Reconcile a full plan against AWS before resuming writes. Keep the bucket through staging teardown.

## Spending and next steps

The staging budget is **USD 20 total**. Terraform does not enforce this cap. Budget for S3 requests and retained versions, including historical lock files, and ECR storage once images are published. Keep application files on R2.

Before adding paid services, estimate the entire run including storage, networking, logging and teardown. Set an expiry, assign cleanup ownership and check for retained resources. A budget alert alone cannot stop spending. Compute, RDS, controlled egress, CloudWatch, runtime permissions and private access testing remain open. Deployment automation belongs to [#125](https://github.com/Glioh/lambda/issues/125).
