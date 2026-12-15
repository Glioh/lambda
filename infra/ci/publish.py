"""Publish immutable amd64 images and check the platform scan, including on reruns."""
import json
import os
import re
import subprocess
import time
from pathlib import Path

APPS = ("api", "worker", "migrate", "web")


def ecr(*args):
    return json.loads(subprocess.check_output(["aws", "ecr", *args, "--output", "json"]))


def digest(value):
    if not re.fullmatch(r"sha256:[a-f0-9]{64}", value):
        raise ValueError("Invalid image digest")
    return value


def platform_digest(image):
    manifest = json.loads(image["imageManifest"])
    if "manifests" not in manifest:
        return digest(image["imageId"]["imageDigest"])
    matches = [item["digest"] for item in manifest["manifests"]
               if item.get("platform", {}).get("os") == "linux"
               and item["platform"].get("architecture") == "amd64"]
    if len(matches) != 1:
        raise ValueError("Expected one linux/amd64 image")
    return digest(matches[0])


def lookup(repo, sha):
    result = ecr("batch-get-image", "--repository-name", repo, "--image-ids", "imageTag=" + sha)
    if result["images"]:
        return result["images"][0]
    if [f["failureCode"] for f in result["failures"]] != ["ImageNotFound"]:
        raise ValueError("Could not resolve release image")
    return None


def scan(repo, child):
    args = ("--repository-name", repo, "--image-id", "imageDigest=" + child)
    subprocess.run(["aws", "ecr", "wait", "image-scan-complete", *args], check=True)
    report = ecr("describe-image-scan-findings", *args)
    if report["imageScanStatus"]["status"] != "COMPLETE":
        raise ValueError("Missing completed scan")
    counts = report["imageScanFindings"]["findingSeverityCounts"]
    if counts.get("HIGH", 0) or counts.get("CRITICAL", 0):
        raise ValueError(f"Blocking OS findings for {repo}")


def publish(app, sha, registry):
    repo = "lambda-staging/" + app
    image = lookup(repo, sha)
    if image is None:
        source = "web" if app == "web" else "api"
        subprocess.run(["docker", "buildx", "build", "--platform", "linux/amd64",
                        "--provenance=mode=min", "--push", "--target", app,
                        "--label", "org.opencontainers.image.revision=" + sha,
                        "-f", f"apps/{source}/Dockerfile", "-t", f"{registry}/{repo}:{sha}", "."], check=True)
        for _ in range(10):
            image = lookup(repo, sha)
            if image:
                break
            time.sleep(2)
        if not image:
            raise ValueError("Published tag unavailable")
    child = platform_digest(image)
    scan(repo, child)
    return {"digest": digest(image["imageId"]["imageDigest"]), "linux_amd64": child}


if __name__ == "__main__":
    account = os.environ["STAGING_ACCOUNT"]
    sha = os.environ["GITHUB_SHA"]
    identity = json.loads(subprocess.check_output(["aws", "sts", "get-caller-identity", "--output", "json"]))
    if (identity["Account"] != account or os.environ["AWS_REGION"] != "us-east-2"
            or not re.fullmatch("[0-9a-f]{40}", sha)):
        raise ValueError("Unexpected AWS target or release")
    registry = account + ".dkr.ecr.us-east-2.amazonaws.com"
    password = subprocess.check_output(["aws", "ecr", "get-login-password"])
    subprocess.run(["docker", "login", "--username", "AWS", "--password-stdin", registry],
                   input=password, check=True)
    try:
        images = {app: publish(app, sha, registry) for app in APPS}
        manifest = json.dumps({"commit": sha, "images": images}, indent=2)
        with Path(os.environ["GITHUB_STEP_SUMMARY"]).open("a", encoding="utf-8") as summary:
            summary.write("## Staging release manifest\n\n```json\n" + manifest + "\n```\n")
    finally:
        subprocess.run(["docker", "logout", registry], check=True)
