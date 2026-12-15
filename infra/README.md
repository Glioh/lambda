# AWS staging foundation

See [Agent and Chat metrics](HARNESS.md) for the CloudWatch dashboard, alert thresholds and local harness instructions.

See the [private mixed ECS trial](PRIVATE-TRIAL.md) and [validation results](TRIAL-EVIDENCE.md) for the disposable deployment.

Staging for [#124](https://github.com/Glioh/lambda/issues/124) targets Ohio (`us-east-2`). Credentials come from the local AWS session. Never commit the account input, credentials, state, or plan files.

The private S3 backend, four ECR repositories, empty ECS cluster and isolated VPC are provisioned. Bootstrap and application infrastructure have separate state keys and native S3 lock files. Review full plans for subsequent deployments.

## Images and execution

The web, API, worker and migration workloads each have an ECS execution role for private ECR pulls and writing to their own CloudWatch log group under `/lambda/staging/`. Log retention is seven days. Use the `execution` Terraform output when defining tasks. Outside the trial these roles have no access to application secrets, Session Manager or Terraform state. Leave task roles unset until application code requires AWS access.

Use the full source commit as the immutable image tag. Review the ECR scan for each Linux amd64 image and select the verified digest for task definitions. Never select the local mock model for staging. ECR basic scanning covers OS packages only. Keep unapproved images out of task definitions and check image storage before publishing additional builds.

## Private development only

This environment has no public site, public load balancer, CloudFront distribution, internet gateway or SSH access. Each of two Ohio zones has an application subnet and a database subnet with local routes only. The default security group has no rules. The only permitted service connections are web to API on TCP 4000 and API, worker and migration tasks to PostgreSQL on TCP 5432. No inbound rule reaches the web tier.

Session Manager forwarding is disabled outside supervised tests. The owner confirmed exclusive control of both administrator identities. This is an operational assumption. An additional administrator could also initiate sessions. Before using real data, enforce owner-only sign-in in the application, restrict the tunnel identity, test denial for another identity and plan external provider connectivity. Do not open public ingress as a fallback.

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

Before adding paid services, estimate the entire run including storage, networking, logging and teardown. Set an expiry, assign cleanup ownership and check for retained resources. A budget alert alone cannot stop spending. See the [trial results](TRIAL-EVIDENCE.md) for private ECS, RDS, access and recovery tests and the [harness guide](HARNESS.md) for CloudWatch measurements. The [connected trial](PRIVATE-TRIAL.md) can use the opt-in temporary outbound relay for provider checks. Deployment automation belongs to [#125](https://github.com/Glioh/lambda/issues/125).

## Disposable tunnel test

The separate `infra/environments/tunnel` root uses `staging/tunnel.tfstate`. It creates a single private test instance, two billed interface endpoints and temporary access controls. It serves only the literal text `lambda-private-probe` on the instance's loopback port 3000. It does not run Lambda, grant human access or prove that the caller is the sole administrator. Keep the application offline until owner-only access is established.

Run the staging privacy check before and after the test. Its exact group inventory intentionally excludes the temporary groups. Use the same verified account and bucket as above, a working Session Manager plugin and an unused local port. Run from the repository root.

```powershell
session-manager-plugin --version
terraform -chdir=infra/environments/tunnel init "-backend-config=bucket=$bucket"
terraform -chdir=infra/environments/tunnel test
terraform -chdir=infra/environments/tunnel plan '-out=probe.tfplan'
# Review the plan for ten additions in the disposable state only.
terraform -chdir=infra/environments/tunnel apply probe.tfplan
$target = terraform -chdir=infra/environments/tunnel output -raw target
# Registration can take several minutes. Wait for "connected" before starting the session.
aws ssm get-connection-status --target $target
aws ssm start-session --target $target --document-name AWS-StartPortForwardingSession --parameters 'portNumber=3000,localPortNumber=13000'
```

Once the node is online and the session opens, check `http://127.0.0.1:13000/` from a second terminal. End the session and immediately clean up, including on partial failure. The guest schedules shutdown after 30 minutes on successful boot. This does **not** remove the billed endpoints or protect against boot failure. The operator must supervise teardown.

```powershell
terraform -chdir=infra/environments/tunnel plan -destroy '-out=cleanup.tfplan'
# Verify that only this probe's resources are selected.
terraform -chdir=infra/environments/tunnel apply cleanup.tfplan
terraform -chdir=infra/environments/tunnel state list
./infra/environments/staging/verify-private.ps1
```

Confirm no tagged endpoints, instances in a billable state or retained disks remain. Never apply the cleanup plan against the persistent staging root.

### Optional private frontend smoke test

Use the same disposable root and cleanup procedure. From empty tunnel state, add `'-var=preview_web=true'` to the creation plan only. Review 26 additions. This starts one Fargate service running the scanned web image by digest, alongside the relay. A dedicated temporary subnet uses private ECR and CloudWatch endpoints and an S3 gateway restricted to regional ECR layers. There is no backend, database, real WorkOS session or outbound internet. Do not enter personal data.

**Stay present until cleanup completes.** The EC2 timer does not stop Fargate or remove endpoints. If the service fails to start, check ECS events and run the same cleanup even after partial deployment.

After ECS reports a running task and the relay is connected, use the remote-host session document instead of forwarding to the probe itself:

```powershell
$task = aws ecs list-tasks --cluster lambda-staging --service-name lambda-private-preview --query 'taskArns[0]' --output text
$ip = aws ecs describe-tasks --cluster lambda-staging --tasks $task --query 'tasks[0].containers[0].networkInterfaces[0].privateIpv4Address' --output text
if ($ip -notmatch '^10\.42\.32\.\d+$') { throw 'Unexpected preview task address' }
aws ssm start-session --target $target --document-name AWS-StartPortForwardingSessionToRemoteHost --parameters "host=$ip,portNumber=3000,localPortNumber=13000"
```

Check the homepage and its JavaScript assets through `http://127.0.0.1:13000/`. Close the tunnel, destroy the disposable root and verify staging privacy as above. The service is temporary. Do not use these placeholder settings for an application release.
