#!/usr/bin/env python3
"""Validate the CI checkout context with real Git and the pinned Knope."""

import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]


class KnopeValidationTests(unittest.TestCase):
    # ci.yml runs `make lint`, and with it `knope --validate`, on the detached
    # merge commit GitHub checks out for a pull request.
    def test_merge_checkout_validation(self):
        with tempfile.TemporaryDirectory(prefix="knope-validation-") as temp:
            work = Path(temp)
            env = {
                key: value for key, value in os.environ.items()
                if not key.startswith(("GIT_", "GITHUB_", "KNOPE_", "XDG_"))
            }
            env.update(
                HOME=str(work / "home"),
                XDG_CONFIG_HOME=str(work / "config"),
                XDG_CACHE_HOME=str(work / "cache"),
                XDG_DATA_HOME=str(work / "data"),
                XDG_STATE_HOME=str(work / "state"),
                GIT_CONFIG_NOSYSTEM="1",
                GIT_CONFIG_GLOBAL=os.devnull,
            )

            def run(*args, success=True):
                result = subprocess.run(
                    args, cwd=work, env=env, capture_output=True, text=True, check=False
                )
                output = result.stdout + result.stderr
                if success:
                    self.assertEqual(result.returncode, 0, output)
                else:
                    self.assertNotEqual(result.returncode, 0, output)
                return output.strip()

            for name in (
                "knope.toml", "CHANGELOG.md", "web/package.json", "app/package.json",
                "plugins/distributed/.claude-plugin/plugin.json",
            ):
                destination = work / name
                destination.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(ROOT / name, destination)
            # The pending change files too: before the first release the
            # manifests hold a pre-release base with no changelog section, and
            # knope validates the release pull request's `$changelog` against
            # the version the change files compute.
            for change in (ROOT / ".changeset").glob("*.md"):
                destination = work / ".changeset" / change.name
                destination.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(change, destination)
            run("git", "init", "--initial-branch=main")
            run("git", "config", "user.name", "Knope validation test")
            run("git", "config", "user.email", "knope-test@example.invalid")
            run("git", "add", ".")
            run("git", "commit", "--message=Base")
            run("git", "switch", "--create", "chore/fixture")
            (work / "topic.txt").write_text("topic\n")
            run("git", "add", "topic.txt")
            run("git", "commit", "--message=Topic")
            topic = run("git", "rev-parse", "HEAD")
            run("git", "switch", "main")
            (work / "base.txt").write_text("base\n")
            run("git", "add", "base.txt")
            run("git", "commit", "--message=New base")
            run("git", "merge", "--no-ff", "--message=Merge", "chore/fixture")
            merge = run("git", "rev-parse", "HEAD")
            tree = run("git", "rev-parse", "HEAD^{tree}")
            self.assertNotEqual(merge, topic)
            self.assertEqual(len(run("git", "rev-list", "--parents", "-n1", "HEAD").split()), 3)
            run("git", "checkout", "--detach", "HEAD")
            self.assertEqual(run("git", "branch", "--show-current"), "")
            run("knope", "--validate")
            self.assertEqual(run("git", "rev-parse", "HEAD"), merge)
            self.assertEqual(run("git", "rev-parse", "HEAD^{tree}"), tree)
            self.assertEqual(run("git", "status", "--porcelain"), "")

            # Caller validation: an invalid workflow is still rejected on the detached checkout.
            with (work / "knope.toml").open("a") as config:
                config.write('\n[[workflows]]\nname = "invalid-workflow"\n'
                             '[[workflows.steps]]\ntype = "SwitchBranches"\n')
            invalid = run("knope", "--validate", success=False)
            self.assertIn("invalid-workflow", invalid)
            self.assertIn("git::no_issue_selected", invalid)
            self.assertEqual(run("git", "rev-parse", "HEAD"), merge)


if __name__ == "__main__":
    unittest.main()
