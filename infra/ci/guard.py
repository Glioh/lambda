"""Fail closed before granting a staging publishing job an OIDC token."""
import json
import os
import re
import subprocess

REPO = "Glioh/lambda"
ENVIRONMENT = "aws-staging-publish"


def api(path):
    return json.loads(subprocess.check_output(["gh", "api", f"repos/{REPO}/{path}"]))


def verify_environment(get=api):
    path = "environments/" + ENVIRONMENT
    policy = get(path).get("deployment_branch_policy") or {}
    if policy.get("custom_branch_policies") is not True or policy.get("protected_branches") is not False:
        raise ValueError("Require a custom environment branch policy")
    allowed = get(path + "/deployment-branch-policies")
    rules = [(item["type"], item["name"]) for item in allowed["branch_policies"]]
    if allowed["total_count"] != 1 or rules != [("branch", "main")]:
        raise ValueError("Allow only the main branch and no tags")


def verify_release(env, get=api):
    sha = env["GITHUB_SHA"]
    if (env["GITHUB_REPOSITORY"] != REPO or env["GITHUB_EVENT_NAME"] != "workflow_dispatch"
            or env["GITHUB_REF"] != "refs/heads/main" or not re.fullmatch("[0-9a-f]{40}", sha)):
        raise ValueError("Require manual dispatch from Glioh/lambda main")
    branch = get("branches/main")
    if not branch["protected"] or branch["commit"]["sha"] != sha:
        raise ValueError("Release must match the current protected main commit")
    verify_environment(get)
    for workflow in ("quality.yml", "api-generated.yml"):
        runs = get(f"actions/workflows/{workflow}/runs?branch=main&event=push&head_sha={sha}&per_page=1")["workflow_runs"]
        if not runs or runs[0]["head_sha"] != sha or runs[0]["conclusion"] != "success":
            raise ValueError(f"Missing successful push run for {workflow} at this commit")


if __name__ == "__main__":
    verify_release(os.environ)
