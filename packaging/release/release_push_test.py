"""The release push uses RELEASE_PUSH_TOKEN, and no other step of the release sees it.

The ruleset on `main` (.github/rulesets/main.json) refuses the workflow's own
token, so the prepare job pushes the release commit with a dedicated secret
(docs/releasing.md). The workflow is read as text: its steps are list items
indented six spaces under `steps:`, and no YAML parser is available here.
"""

from pathlib import Path
import re
import unittest

ROOT = Path(__file__).resolve().parents[2]
WORKFLOW = ROOT / ".github/workflows/release.yml"
SECRET = "${{ secrets.RELEASE_PUSH_TOKEN }}"
CHECK = "Check the release push token"
PUSH = "Push the release commit and tag"


def jobs(text):
    """Each job's lines by job name: keys indented two spaces under `jobs:`."""
    body = text.split("\njobs:\n", 1)[1]
    found = {}
    name = None
    for line in body.splitlines():
        match = re.match(r"^  ([A-Za-z0-9_-]+):$", line)
        if match:
            name = match.group(1)
            found[name] = []
        elif name is not None:
            found[name].append(line)
    return found


def steps(job_lines):
    """The job's steps as (name, text), in order; unnamed steps by their `uses`."""
    found = []
    current = None
    for line in job_lines:
        if line.startswith("      - "):
            current = [line]
            found.append(current)
        elif current is not None and (line.startswith("        ") or not line.strip()):
            current.append(line)
        else:
            current = None
    named = []
    for lines in found:
        text = "\n".join(lines)
        match = re.search(r"^\s*-?\s*(?:name|uses): (.+)$", text, re.MULTILINE)
        named.append((match.group(1).strip(), text))
    return named


class ReleasePushTokenTests(unittest.TestCase):
    def setUp(self):
        self.text = WORKFLOW.read_text()
        self.jobs = jobs(self.text)
        self.assertIn("prepare", self.jobs)
        self.prepare = steps(self.jobs["prepare"])
        self.names = [name for name, _ in self.prepare]
        self.assertIn(CHECK, self.names)
        self.assertIn(PUSH, self.names)

    def step(self, name):
        return dict(self.prepare)[name]

    def test_only_the_check_and_the_push_see_the_secret(self):
        holders = [name for name, text in self.prepare if "RELEASE_PUSH_TOKEN }}" in text]
        self.assertEqual(holders, [CHECK, PUSH])
        # Nowhere else: not in another job, not in a job or workflow `env`.
        self.assertEqual(self.text.count("secrets.RELEASE_PUSH_TOKEN"), 2)
        for name in holders:
            self.assertIn(f"RELEASE_PUSH_TOKEN: {SECRET}", self.step(name))

    def test_the_push_step_pushes_with_the_secret(self):
        push = self.step(PUSH)
        self.assertIn('git push --atomic --no-verify origin HEAD:refs/heads/main "refs/tags/$TAG"', push)
        self.assertIn('GIT_CONFIG_VALUE_0="AUTHORIZATION: basic $auth"', push)
        self.assertIn("x-access-token:%s' \"$RELEASE_PUSH_TOKEN\"", push)
        self.assertNotIn("github.token", push)
        self.assertNotIn("GITHUB_TOKEN", push)
        # It runs no repository script while it holds the token.
        self.assertNotRegex(push, r"(packaging/|make |devbox |knope )")
        pushes = [name for name, text in self.prepare if "git push" in text]
        self.assertEqual(pushes, [PUSH])

    def test_the_checkout_leaves_no_token_in_the_git_config(self):
        checkout = self.prepare[0][1]
        self.assertIn("actions/checkout@", checkout)
        self.assertIn("persist-credentials: false", checkout)

    def test_the_check_runs_before_any_build_work(self):
        check = self.step(CHECK)
        self.assertIn('if [ -z "$RELEASE_PUSH_TOKEN" ]; then', check)
        self.assertIn("exit 1", check)
        build = self.names.index("Free runner disk space")
        self.assertLess(self.names.index(CHECK), build)
        for name in self.names[: self.names.index(CHECK)]:
            code = "\n".join(
                line for line in self.step(name).splitlines() if not line.lstrip().startswith("#")
            )
            self.assertNotRegex(code, r"(devbox|make |knope)")

    def test_prepare_does_not_write_with_the_workflow_token(self):
        prepare = "\n".join(self.jobs["prepare"])
        permissions = prepare.split("    permissions:\n", 1)[1].split("    outputs:", 1)[0]
        self.assertIn("contents: read", permissions)
        self.assertNotIn("write", permissions)


if __name__ == "__main__":
    unittest.main()
