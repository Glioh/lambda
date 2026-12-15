# Staging release automation

The [AWS checks](../../.github/workflows/aws-checks.yml) run for every push and pull request, including changes outside the infrastructure tree. They use mocked providers, local state and no AWS token. The [publisher](../../.github/workflows/aws-publish.yml) is a separate manual operation. It cannot provision hosts, read state, change IAM, run a migration or update ECS. This first stage of [#125](https://github.com/Glioh/lambda/issues/125) leaves the deployment and EC2 refresh workflows pending.

## One-time preparation

1. Review and merge the application, staging foundation and workflows into the protected `main` branch. GitHub must have the dispatch workflow on its default branch. Keep the existing Quality and API generated output workflows enabled. Require pull requests and review changes to workflows, Dockerfiles and Terraform before merging.
2. Use a new environment named `aws-staging-publish` in Glioh/lambda. Set selected deployment branches and tags to one **branch** rule named `main`, with no tags or wildcards. Set the environment variable `AWS_STAGING_ACCOUNT_ID` to the expected staging account. Configure owner review before enabling access. Keep the existing Preview and Production environments separate. Never save AWS access keys in GitHub.
3. Check `gh api repos/Glioh/lambda/actions/oidc/customization/sub` for the default, non-immutable subject prefix `repo:Glioh/lambda`. From this directory run `python -B -c "import guard; guard.verify_environment()"` with the administrator's GitHub session. Confirm AWS has no existing provider for the same issuer. If one exists, reconcile ownership before proceeding.
4. Use the [verified bootstrap backend](../README.md) and the staging administrator session. Review a saved plan with `-var=enable_staging_publisher=true`. Expect only the GitHub provider, staging publisher role and its inline policy. Revalidate the planned trust as an IAM assume-role policy and the permissions as an identity policy with Access Analyzer. A trust subject naming an environment depends on GitHub to enforce the branch. The audience must match `sts.amazonaws.com`. Do not apply until these checks pass. Preserve the opt-in on later bootstrap plans while publishing is enabled.
5. Verify the four immutable staging repositories have scan-on-push enabled. Dispatch **Publish staging images** from the current main commit. The guard checks the latest successful push runs for both required workflows at that SHA and repeats after environment approval. A missing check, expired approval context, changed main tip or unreadable policy stops the job. Do not grant a personal token to work around an unreadable environment.

## Release and recovery

The job uses a short-lived AWS session named for the GitHub run and attempt. Every image uses the same full Git commit as its ECR tag. The job checks the linux/amd64 manifest for high and critical OS findings, including when resuming a partial publication. A failed scan blocks the completed manifest. Remediate in a new commit. ECR basic scanning does not establish application dependency safety. Release tags must be written only by the trusted publisher or a verified bootstrap operator. Reusing existing tags assumes those writers are trusted.

The run summary contains the commit and index and platform digests. It contains no Terraform plan, state, registry credentials or account ID. No service changes automatically. Keep the last healthy revision until a separate deployment has passed smoke tests. Future mutating workflows must share `lambda-staging-mutations` and leave in-progress runs uncancelled.

To stop new sessions, disable the publishing workflow and revoke the role trust through the administrator session. Review CloudTrail for the run session name and revoke outstanding role sessions if needed. A reviewed bootstrap plan with the flag disabled removes the role and its provider. First check whether any other workload has adopted that provider. Keep image repositories and Terraform state intact.

## Local checks

Run `python -B -m unittest discover -s infra/ci`, `actionlint .github/workflows/aws-checks.yml .github/workflows/aws-publish.yml` and the Terraform checks from the validation workflow. Use a fresh checkout for offline initialization to avoid changing the operator's configured backends. No production role, live OIDC exchange or host rollout is implied by passing the offline tests.
