import json
import unittest
from unittest.mock import patch

import guard
import publish

SHA = "a" * 40
DIGEST = "sha256:" + "b" * 64
ENV = dict(GITHUB_REPOSITORY="Glioh/lambda", GITHUB_REF="refs/heads/main",
           GITHUB_EVENT_NAME="workflow_dispatch", GITHUB_SHA=SHA)


class ReleaseGate(unittest.TestCase):
    def setUp(self):
        self.branch = {"protected": True, "commit": {"sha": SHA}}
        self.rules = {"total_count": 1, "branch_policies": [{"name": "main", "type": "branch"}]}
        self.run = {"head_sha": SHA, "conclusion": "success"}

    def get(self, path):
        if path == "branches/main":
            return self.branch
        if path.endswith("/deployment-branch-policies"):
            return self.rules
        if path == "environments/aws-staging-publish":
            return {"deployment_branch_policy": {"custom_branch_policies": True, "protected_branches": False}}
        return {"workflow_runs": [self.run]}

    def test_main(self):
        guard.verify_release(ENV, self.get)

    def test_wrong_source(self):
        for key, value in [("GITHUB_REPOSITORY", "fork/lambda"), ("GITHUB_REF", "refs/heads/go-migration"),
                           ("GITHUB_EVENT_NAME", "pull_request"), ("GITHUB_SHA", "d" * 40)]:
            with self.assertRaises(ValueError):
                guard.verify_release(dict(ENV, **{key: value}), self.get)

    def test_wrong_rules(self):
        for rule in [{"type": "tag", "name": "main"}, {"type": "branch", "name": "*"}]:
            self.rules["branch_policies"] = [rule]
            with self.assertRaises(ValueError):
                guard.verify_release(ENV, self.get)

    def test_failed_or_wrong_revision(self):
        for field, value in [("conclusion", "failure"), ("head_sha", "e" * 40)]:
            with self.assertRaises(ValueError), patch.dict(self.run, {field: value}):
                guard.verify_release(ENV, self.get)


class ImageRelease(unittest.TestCase):
    def test_platform(self):
        child = {"digest": DIGEST, "platform": {"architecture": "amd64", "os": "linux"}}
        for entries in ([], [child, child]):
            with self.assertRaises(ValueError):
                publish.platform_digest({"imageManifest": json.dumps({"manifests": entries})})
        self.assertEqual(publish.platform_digest({"imageManifest": json.dumps({"manifests": [{}, child]})}), DIGEST)

    @patch("publish.subprocess.run")
    @patch("publish.ecr")
    def test_reject_findings(self, ecr, run):
        for severity in ("CRITICAL", "HIGH"):
            ecr.return_value = {"imageScanStatus": {"status": "COMPLETE"},
                                "imageScanFindings": {"findingSeverityCounts": {severity: 1}}}
            with self.assertRaises(ValueError):
                publish.scan("repo", DIGEST)

    @patch("publish.subprocess.run")
    @patch("publish.scan")
    @patch("publish.lookup")
    def test_immutable_retry(self, lookup, scan, run):
        lookup.return_value = {"imageManifest": "{}", "imageId": {"imageDigest": DIGEST}}
        self.assertEqual(publish.publish("api", SHA, "registry")["digest"], DIGEST)
        scan.assert_called_once_with("lambda-staging/api", DIGEST)
        run.assert_not_called()
