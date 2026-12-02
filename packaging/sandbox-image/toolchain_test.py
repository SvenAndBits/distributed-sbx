"""Keep real sandbox recipe inputs and their proof preconditions synchronized."""

from pathlib import Path
import re
import subprocess
import unittest


ROOT = Path(__file__).resolve().parents[2]
COMMAND_TIMEOUT_SECONDS = 10


def source(path):
    return (ROOT / path).read_text()


class SandboxToolchainTests(unittest.TestCase):
    def test_current_base_and_executed_fixture_images(self):
        sandbox = source("packaging/sandbox-image/Dockerfile")
        base = "debian:trixie-slim@sha256:a72b4433de1cf7d6bae0c4cee74d0547f58601a643b3375f070c51600d63b6b2"
        self.assertEqual(sandbox.count("FROM " + base), 1)
        smoke = source("packaging/smoke-image/Dockerfile")
        self.assertIn("FROM alpine/git:2.54.0\n", smoke)
        proof = source("packaging/sandbox-image/prove.sh")
        self.assertEqual(proof.count("alpine:3.24.4"), 5)
        for path, image in (
            ("daemon/node/e2e/golden_cache_runtime_test.go", "docker.io/library/busybox:1.38.0"),
            ("daemon/sandbox/vm/opencode_proxy_proof_test.go", "docker.io/library/alpine:3.24.4"),
        ):
            with self.subTest(path=path):
                self.assertIn(image, source(path))

    def test_default_image_carries_no_agent(self):
        code = "\n".join(
            line for line in source("packaging/sandbox-image/Dockerfile").splitlines()
            if not line.lstrip().startswith("#")
        )
        for agent in ("claude", "opencode"):
            with self.subTest(agent=agent):
                self.assertNotIn(agent, code.lower())
        self.assertEqual(source("packaging/sandbox-image/VERSION").strip(), "3.0.0")
        release = source(".github/workflows/release.yml")
        self.assertNotIn("com.distributed.harness", release)
        self.assertIn("for agent in claude opencode", source("packaging/sandbox-image/check.sh"))

    def test_glab_archives_match_development_pin_and_real_cli_proofs(self):
        flake = source("packaging/devbox/glab/flake.nix")
        self.assertIn('version = "1.128.0";', flake)
        # Official v1.128.0 checksums.txt, shared with the native development package.
        digests = {
            "amd64": "bc024819e7598b19429a199cd87f640d98b2b67416d8ad796f19e4260b57a7c7",
            "arm64": "60d0512085a8c1be7c5ef51aa7e4ee28213444cea0376b3260707d90489199ea",
        }
        for path in ("packaging/sandbox-image/Dockerfile", "packaging/smoke-image/Dockerfile"):
            recipe = source(path)
            with self.subTest(path=path):
                self.assertIn(
                    "https://gitlab.com/gitlab-org/cli/-/releases/v1.128.0/downloads/"
                    "glab_1.128.0_linux_${arch}.tar.gz", recipe
                )
                for arch, digest in digests.items():
                    self.assertIn(f'sha256 = "{digest}";', flake)
                    self.assertRegex(recipe, rf"(?:{arch}\)|arch={arch};) checksum={digest} ;;")
                self.assertLess(recipe.index("sha256sum -c -"), recipe.index("tar -xzf /tmp/glab.tar.gz"))
        self.assertIn('"glab 1.128.0 "', source("packaging/sandbox-image/check.sh"))
        self.assertIn('"glab 1.128.0 "', source("daemon/sandbox/smoke/gitlab_test.go"))

    def test_nushell_verified_musl_archives_and_exact_image_check(self):
        recipe = source("packaging/sandbox-image/Dockerfile")
        self.assertIn("ARG NU_VERSION=0.116.1\n", recipe)
        # https://github.com/nushell/nushell/releases/download/0.116.1/SHA256SUMS
        for arch, triple, digest in (
            ("AMD64", "x86_64", "13ef75df08df30f8d7b031df538e82a52c6e74ce839b1a9091c3a3f1969c3742"),
            ("ARM64", "aarch64", "b103770c00bf322c409caa007aad44882d1cc5d24d82f719f877812ac33d6ad1"),
        ):
            self.assertIn(f"ARG NU_SHA256_{arch}={digest}\n", recipe)
            self.assertIn(f'triple={triple}-unknown-linux-musl; sha="$NU_SHA256_{arch}"', recipe)
        check = source("packaging/sandbox-image/check.sh")
        self.assertIn('test "$(nu --version)" = 0.116.1', check)
        self.assertIn('echo "$sha  /tmp/$archive" | sha256sum -c -', recipe)

    def test_glab_install_guidance_names_the_tested_baseline(self):
        for path in (
            "daemon/projects/gitlab.go",
            "daemon/projects/gitlab_test.go",
            "daemon/projects/gitlab_clone_test.go",
            "daemon/sandbox/vm/prepare.go",
        ):
            with self.subTest(path=path):
                self.assertIn("glab 1.128.0", source(path))
                self.assertNotIn("glab 1.123.0", source(path))
        guide = source("docs/gitlab-account.md")
        self.assertIn("Install `glab` 1.128.0 on the node", guide)
        self.assertNotIn("1.128.0 or later", guide)

    def test_buildx_has_one_verified_upstream_plugin_and_retains_inventory_key(self):
        recipe = source("packaging/sandbox-image/Dockerfile")
        self.assertIn("ARG BUILDX_VERSION=0.38.2\n", recipe)
        # Official v0.38.2 release asset digests.
        amd64 = "7992ec09413b80ff57ba4e081f56fc833d7bac1d5e71143c6c809e7e6065f6d6"
        arm64 = "46c0f334772de3cb0b341cc415caf7339fb5cfc8b8438ebcb5a10e7f23800d36"
        for arch, digest in (("AMD64", amd64), ("ARM64", arm64)):
            self.assertIn(f"ARG BUILDX_SHA256_{arch}={digest}\n", recipe)
            self.assertIn(f'{arch.lower()}) checksum="$BUILDX_SHA256_{arch}" ;;', recipe)
        # Execute the recipe's actual platform selection with real bash, without
        # downloading or substituting a Buildx executable before image qualification.
        buildx = recipe.split("ARG BUILDX_VERSION=", 1)[1]
        selection = re.search(r'case "\$arch" in .*?esac;', buildx, re.DOTALL).group()
        script = 'arch=$1\n' + selection.replace("\\\n", "") + '\nprintf "%s" "$checksum"'
        for arch, expected in (("amd64", amd64), ("arm64", arm64), ("ppc64le", None)):
            with self.subTest(arch=arch):
                result = subprocess.run(
                    ["bash", "-eu", "-c", script, "buildx-platform", arch],
                    env={"BUILDX_SHA256_AMD64": amd64, "BUILDX_SHA256_ARM64": arm64},
                    capture_output=True, text=True, timeout=COMMAND_TIMEOUT_SECONDS, check=False,
                )
                if expected is None:
                    self.assertEqual(result.returncode, 1)
                    self.assertIn("Unsupported Buildx architecture: ppc64le", result.stderr)
                else:
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(result.stdout, expected)
        for install in re.findall(r"apt-get install[^\n]+", recipe):
            self.assertNotIn("docker-buildx-plugin", install)
        download = recipe.index('curl -fsSL "https://github.com/docker/buildx/releases/')
        verify = recipe.index('echo "$checksum  /tmp/docker-buildx" | sha256sum -c -', download)
        install = recipe.index("install -Dm755 /tmp/docker-buildx /usr/local/lib/docker/cli-plugins/docker-buildx", verify)
        self.assertLess(download, verify)
        self.assertLess(verify, install)
        self.assertIn('buildx_answer="$(docker buildx version)"', recipe)
        self.assertIn('echo "docker-buildx-plugin=$buildx_answer";', recipe)
        dpkg_inventory = re.search(r"dpkg-query -W[^\n]+", recipe).group()
        self.assertNotIn("docker-buildx-plugin", dpkg_inventory)
        self.assertIn('"github.com/docker/buildx v0.38.2 "', source("packaging/sandbox-image/check.sh"))


if __name__ == "__main__":
    unittest.main()
