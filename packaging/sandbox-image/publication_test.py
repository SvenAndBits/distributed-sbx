import os
from pathlib import Path
import subprocess
import tempfile
import unittest


class Publication(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.remote = self.root / "remote.git"
        self.command("git", "init", "--bare", "-b", "main", str(self.remote), cwd=self.root)
        self.checkouts = 0
        seed = self.checkout()
        (seed / "VERSION").write_text("1.0.0\n")
        self.command("git", "add", ".", cwd=seed)
        self.command("git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-q", "-m", "Recipe", cwd=seed)
        self.command("git", "push", "-q", "origin", "main", cwd=seed)
        self.publication = Path(__file__).resolve().with_name("publication.sh")

    def command(self, *args, cwd, run="100", success=True):
        result = subprocess.run(args, cwd=cwd, env={**os.environ, "GITHUB_RUN_ID": run}, capture_output=True, text=True)
        if success:
            self.assertEqual(result.returncode, 0, result.stderr)
        else:
            self.assertNotEqual(result.returncode, 0, result.stdout)
        return result

    def checkout(self):
        # Each workflow job starts from a fresh checkout.
        self.checkouts += 1
        repo = self.root / f"checkout-{self.checkouts}"
        self.command("git", "clone", "--quiet", str(self.remote), str(repo), cwd=self.root)
        return repo

    def run_mode(self, mode, version, run="100", success=True):
        return self.command("bash", str(self.publication), mode, version, cwd=self.checkout(), run=run, success=success)

    def decide(self, version):
        return self.run_mode("decide", version).stdout.strip()

    def published_tags(self):
        return self.command("git", "ls-remote", "--tags", "--refs", str(self.remote), cwd=self.root).stdout

    def test_a_version_is_published_only_once_recorded(self):
        self.assertEqual(self.decide("1.0.0"), "publish")
        self.run_mode("check", "1.0.0")
        self.assertEqual(self.decide("1.0.0"), "publish")
        self.run_mode("record", "1.0.0")
        self.assertEqual(self.decide("1.0.0"), "published")
        self.assertIn("refs/tags/sandbox-image/v1.0.0", self.published_tags())

    def test_rerun_of_failed_jobs_completes_the_publication(self):
        self.run_mode("check", "1.0.0")
        self.run_mode("record", "1.0.0")
        # The same run repeats the push and the record after a later step failed.
        self.run_mode("check", "1.0.0")
        self.run_mode("record", "1.0.0")
        self.assertEqual(self.published_tags().count("sandbox-image/v1.0.0"), 1)

    def test_unpublished_attempt_does_not_block_a_later_run(self):
        self.run_mode("check", "1.0.0", run="100")
        self.assertEqual(self.decide("1.0.0"), "publish")
        self.run_mode("check", "1.0.0", run="101")
        self.run_mode("record", "1.0.0", run="101")
        self.assertEqual(self.decide("1.0.0"), "published")

    def test_another_runs_publication_is_not_overwritten(self):
        self.run_mode("record", "1.0.0", run="100")
        for mode in ["check", "record"]:
            refused = self.run_mode(mode, "1.0.0", run="101", success=False)
            self.assertIn("published by another workflow run", refused.stderr)

    def test_an_older_version_cannot_move_latest_back(self):
        self.run_mode("record", "1.1.0", run="100")
        for mode in ["decide", "check", "record"]:
            refused = self.run_mode(mode, "1.0.9", run="101", success=False)
            self.assertIn("below the published 1.1.0", refused.stderr)
        self.assertNotIn("sandbox-image/v1.0.9", self.published_tags())
        self.assertEqual(self.decide("1.2.0"), "publish")

    def test_invalid_arguments_fail(self):
        for mode, version in [("decide", "1.0"), ("check", "01.0.0"), ("claim", "1.0.0")]:
            with self.subTest(mode=mode, version=version):
                refused = self.run_mode(mode, version, success=False)
                self.assertIn("Usage:", refused.stderr)


if __name__ == "__main__":
    unittest.main()
