"""RELEASE_PUSH_TOKEN stays in the two release jobs that run no build code.

The ruleset on `main` (.github/rulesets/main.json) refuses the workflow's own
token, so the release commit is pushed with a dedicated secret
(docs/releasing.md). `check-push-token` checks it before anything is built;
`prepare` builds the release commit without it and hands it on as a bundle;
`push` checks the bundle with check-release-commit.sh from the dispatched
commit and pushes it. The workflow is parsed with Ruby's
standard YAML library, which devbox provides; Python has no YAML parser here.
"""

import json
from pathlib import Path
import tomllib
import re
import subprocess
import unittest

ROOT = Path(__file__).resolve().parents[2]
WORKFLOW = ROOT / ".github/workflows/release.yml"
SECRET = "secrets.RELEASE_PUSH_TOKEN"
TOKEN_JOBS = {"check-push-token", "push"}
ALLOWED_ACTIONS = {"actions/checkout", "actions/download-artifact"}
# A program or script that is not part of the runner image's git and shell.
BUILD_CODE = re.compile(r"(packaging/|\./|\.sh\b|\bmake\b|\bdevbox\b|\bpnpm\b|\bnpm\b|\bnpx\b|\bknope\b|\bgh\b)")
# The one repository script a token job runs, from its checkout of the
# dispatched commit.
CHECK_SCRIPT = 'packaging/release/check-release-commit.sh "$GITHUB_SHA" "$TAG" "$VERSION"'
TO_JSON = "require 'yaml'; require 'json'; puts JSON.generate(YAML.safe_load_file(ARGV[0]))"


def load(path):
    out = subprocess.run(["ruby", "-e", TO_JSON, str(path)], check=True, capture_output=True, text=True, timeout=30)
    return json.loads(out.stdout)


def needs(job):
    value = job.get("needs", [])
    return [value] if isinstance(value, str) else value


class ReleasePushTokenTests(unittest.TestCase):
    def setUp(self):
        self.text = WORKFLOW.read_text()
        self.jobs = load(WORKFLOW)["jobs"]
        for name in ("check-push-token", "prepare", "push"):
            self.assertIn(name, self.jobs)

    def steps(self, job):
        return self.jobs[job]["steps"]

    def step(self, job, name):
        found = [step for step in self.steps(job) if step.get("name") == name]
        self.assertEqual(len(found), 1, name)
        return found[0]

    def test_only_the_check_and_push_jobs_see_the_secret(self):
        holders = {name for name, job in self.jobs.items() if SECRET in json.dumps(job)}
        self.assertEqual(holders, TOKEN_JOBS)
        for name in TOKEN_JOBS:
            job = self.jobs[name]
            self.assertNotIn(SECRET, json.dumps(job.get("env", {})), name)
            with_secret = [step.get("name") for step in job["steps"] if SECRET in json.dumps(step)]
            self.assertEqual(len(with_secret), 1, name)
        self.assertEqual(
            self.step("push", "Push the release commit and tag")["env"],
            {"RELEASE_PUSH_TOKEN": "${{ secrets.RELEASE_PUSH_TOKEN }}"},
        )

    def test_no_expression_exposes_every_secret(self):
        for pattern in (r"toJSON\(\s*secrets\s*\)", r"secrets\s*:\s*inherit", r"secrets\s*\["):
            self.assertNotRegex(self.text, re.compile(pattern, re.IGNORECASE))

    def test_token_jobs_run_no_build_code(self):
        for name in TOKEN_JOBS:
            for step in self.steps(name):
                if "uses" in step:
                    action, _, ref = step["uses"].partition("@")
                    self.assertIn(action, ALLOWED_ACTIONS, name)
                    self.assertRegex(ref, r"^[0-9a-f]{40}$", step["uses"])
                    if action == "actions/checkout":
                        self.assertIs(step["with"]["persist-credentials"], False, name)
                        self.assertEqual(step["with"]["ref"], "${{ github.sha }}", name)
                else:
                    run = step["run"]
                    if (name, step.get("name")) == ("push", "Check the release commit"):
                        self.assertEqual(run.count(CHECK_SCRIPT), 1)
                        run = run.replace(CHECK_SCRIPT, "")
                    self.assertNotRegex(run, BUILD_CODE, f"{name}: {step.get('name')}")
        self.assertFalse(any("uses" in step for step in self.steps("check-push-token")))

    def test_prepare_has_no_secret_and_reads_only(self):
        prepare = self.jobs["prepare"]
        self.assertEqual(prepare["permissions"], {"contents": "read"})
        self.assertNotIn("RELEASE_PUSH_TOKEN", json.dumps(prepare))
        self.assertIs(prepare["steps"][0]["with"]["persist-credentials"], False)
        self.assertEqual(self.jobs["check-push-token"]["permissions"], {})
        self.assertEqual(self.jobs["push"]["permissions"], {"contents": "read"})

    def test_the_check_runs_first_and_proves_push_access(self):
        self.assertEqual(needs(self.jobs["prepare"]), ["check-push-token"])
        self.assertEqual(needs(self.jobs["check-push-token"]), [])
        check = self.step("check-push-token", "Check the release push token")["run"]
        self.assertIn('if [ -z "$RELEASE_PUSH_TOKEN" ]; then', check)
        self.assertIn("push --dry-run", check)

    def test_push_checks_the_bundle_before_pushing(self):
        names = [step.get("name") for step in self.steps("push")]
        self.assertLess(names.index("Check the release commit"), names.index("Push the release commit and tag"))
        verify = self.step("push", "Check the release commit")["run"]
        for check in (
            'git bundle verify --quiet "$bundle"',
            '[ "$TAG" = "v$VERSION" ]',
            '[ "$refs" = "HEAD refs/tags/$TAG" ]',
            '[ "$(git rev-parse "refs/tags/$TAG^{commit}")" = "$commit" ]',
            CHECK_SCRIPT,
        ):
            self.assertIn(check, verify)
        self.assertLess(verify.index('[ "$TAG" = "v$VERSION" ]'), verify.index("git fetch"))
        push = self.step("push", "Push the release commit and tag")["run"]
        self.assertIn('GIT_CONFIG_VALUE_0="AUTHORIZATION: basic $auth"', push)
        self.assertIn("git push --atomic --no-verify", push)
        self.assertNotIn("--force", push)
        pushes = [name for name, job in self.jobs.items() if "git push" in json.dumps(job)]
        self.assertEqual(set(pushes) - {"check-push-token"}, {"push", "publish"})

    def test_every_build_job_waits_for_the_push(self):
        self.assertEqual(needs(self.jobs["push"]), ["prepare"])
        for name, job in self.jobs.items():
            if name in {"check-push-token", "prepare", "push"}:
                continue
            with self.subTest(job=name):
                self.assertIn("push", needs(job))
                self.assertIn("prepare", needs(job))

    def test_the_check_script_runs_only_the_shared_rewrite(self):
        # check-release-commit.sh comes from the checkout of the dispatched
        # commit; so does the one file it runs, from its own directory.
        script = (ROOT / "packaging/release/check-release-commit.sh").read_text()
        self.assertIn('rewrite="$(cd "$(dirname "$0")" && pwd)/rewrite-module-path.pl"', script)
        code = "\n".join(line for line in script.splitlines() if not line.lstrip().startswith("#"))
        # Its own name appears only in its usage message.
        self.assertEqual(
            set(re.findall(r"[\w./-]+\.(?:sh|pl|py)\b", code)), {"/rewrite-module-path.pl", "check-release-commit.sh"}
        )
        self.assertEqual(code.count('perl "$rewrite"'), 2)
        self.assertNotRegex(code, r"(packaging/|\bmake\b|\bdevbox\b|\bpnpm\b|\bknope\b|\bsource\b|^\s*\. )")
        self.assertTrue((ROOT / "packaging/release/rewrite-module-path.pl").is_file())

    def test_the_check_script_knows_every_versioned_file(self):
        knope = tomllib.loads((ROOT / "knope.toml").read_text())
        versioned = [entry if isinstance(entry, str) else entry["path"] for entry in knope["package"]["versioned_files"]]
        script = (ROOT / "packaging/release/check-release-commit.sh").read_text()
        match = re.search(r"^manifests=\((.*)\)$", script, re.MULTILINE)
        self.assertIsNotNone(match)
        self.assertEqual(match.group(1).split(), versioned)


if __name__ == "__main__":
    unittest.main()
