#!/usr/bin/env python3
"""Exercise the declared native pnpm package and its bundled node-gyp."""

import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
VERSION = json.loads((ROOT / "daemon/sandbox/opencodelogin/package.json").read_text())["packageManager"].removeprefix(
    "pnpm@"
)
COMMAND_TIMEOUT_SECONDS = 120


class NativePnpmTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.binary = Path(shutil.which("pnpm")).resolve()
        cls.package = cls.binary.parent.parent
        cls.payload = cls.binary.parent / "dist"

    def run_pnpm(self, args, cwd, env=None, binary=None):
        result = subprocess.run(
            [str(binary or self.binary), *args],
            cwd=cwd,
            env=env,
            capture_output=True,
            text=True,
            timeout=COMMAND_TIMEOUT_SECONDS,
            check=False,
        )
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        return result.stdout + result.stderr

    def test_exact_upstream_archive_pins(self):
        source = (ROOT / "packaging/devbox/native/flake.nix").read_text()
        pins = re.findall(r'(\S+) = \{ platform = "([^"]+)"; sha256 = "([0-9a-f]+)"; \};', source)
        self.assertEqual(
            {system: (target, digest) for system, target, digest in pins},
            {
                "x86_64-linux": (
                    "linux-x64-musl",
                    "faaed5856527e4f1e8d5e16edf797c6e643cbe1521e3d15e2d791e8295489fb1",
                ),
                "aarch64-linux": (
                    "linux-arm64-musl",
                    "86c80eb744b1ff41ca7400bb1f8ca5fb522b2101da39ac93bd45f3bc652e5cfb",
                ),
                "aarch64-darwin": (
                    "darwin-arm64",
                    "9b647f634d7e8f23162c9d3d1d0e0950d1152402ca0f4c331583ed7c75cd3706",
                ),
            },
        )
        self.assertIn(f'version = "{VERSION}";', source)
        self.assertIn(f'https://github.com/pnpm/pnpm/releases/download/v{VERSION}/pnpm-', source)
        self.assertNotIn("generic-rust.nix", source)

    def test_upstream_executable_bytes(self):
        # These are the executable bytes from the verified release archives,
        # before Nix installation: no loader, signature or stripping rewrite.
        fingerprints = {
            ("Linux", "x86_64"): "181f7306d0f7aad15486b3b29c404c0f8513d23cfab0cbaf41cf0ea5a6ca5de7",
            ("Linux", "aarch64"): "8fbffd1234b06c446c25c511e340b297f8f1d5b5c3887484835035dea30718e5",
            ("Darwin", "arm64"): "eff3e14790ea5d22613f1d87d02ce944c6e6ca75c9191480e9ca29bfceebc6bd",
        }
        with self.binary.open("rb") as executable:
            actual = hashlib.file_digest(executable, "sha256").hexdigest()
        self.assertEqual(actual, fingerprints[(platform.system(), platform.machine())])

    def test_version_aliases_and_completions(self):
        with tempfile.TemporaryDirectory(prefix="pnpm-aliases-") as temp:
            for alias in ("pnpm", "pn"):
                output = self.run_pnpm(["--version"], temp, binary=self.binary.parent / alias)
                self.assertEqual(output.strip(), VERSION)
            for alias in ("pnpx", "pnx"):
                output = self.run_pnpm(["--help"], temp, binary=self.binary.parent / alias)
                self.assertIn("Usage: pnpm dlx", output)
        for name in (
            "bash-completion/completions/pnpm.bash",
            "fish/vendor_completions.d/pnpm.fish",
            "zsh/site-functions/_pnpm",
        ):
            self.assertGreater((self.package / "share" / name).stat().st_size, 0)

    def test_node_gyp_payload_and_frozen_native_build_approvals(self):
        node_gyp = self.payload / "node-gyp-bin/node-gyp"
        self.assertTrue(os.access(node_gyp, os.X_OK))
        self.assertTrue((self.payload / "node_modules/node-gyp/bin/node-gyp.js").is_file())
        self.assertTrue((self.payload / "node_modules/node-gyp/gyp/gyp_main.py").is_file())
        node = Path(subprocess.check_output(
            ["node", "-p", "process.execPath"], text=True, timeout=COMMAND_TIMEOUT_SECONDS
        ).strip())
        node_root = node.parent.parent
        self.assertTrue((node_root / "include/node/node_api.h").is_file())
        with tempfile.TemporaryDirectory(prefix="pnpm-native-") as temp:
            work = Path(temp)
            env = dict(
                os.environ,
                HOME=str(work / "home"),
                XDG_CACHE_HOME=str(work / "cache"),
                npm_config_nodedir=str(node_root),
                npm_config_jobs="1",
                MAKEFLAGS="-j1",
            )
            # The selected Node headers and local file dependencies keep this real
            # lifecycle-build proof independent of registry/header downloads.
            env.pop("npm_config_node_gyp", None)
            (work / "package.json").write_text(json.dumps({
                "private": True,
                "packageManager": f"pnpm@{VERSION}",
                "dependencies": {
                    "native-allowed": "file:./native-allowed",
                    "native-denied": "file:./native-denied",
                },
            }))
            # Upstream requires an exact dep-path approval for non-registry
            # sources; a bare package name approves registry identities only.
            (work / "pnpm-workspace.yaml").write_text(
                "allowBuilds:\n  'native-allowed@file:native-allowed': true\n"
                "  native-denied: false\n"
            )
            for name in ("native-allowed", "native-denied"):
                package = work / name
                package.mkdir()
                (package / "package.json").write_text(json.dumps({
                    "name": name,
                    "version": "1.0.0",
                    "gypfile": True,
                    "scripts": {"install": "node-gyp rebuild"},
                }))
                (package / "binding.gyp").write_text(json.dumps({
                    "targets": [{"target_name": "native_probe", "sources": ["addon.c"]}],
                }))
                (package / "addon.c").write_text(
                    "#include <node_api.h>\n"
                    "napi_value Init(napi_env env, napi_value exports) {\n"
                    "  napi_value value; napi_create_int32(env, 42, &value);\n"
                    "  napi_set_named_property(env, exports, \"value\", value); return exports;\n"
                    "}\nNAPI_MODULE(NODE_GYP_MODULE_NAME, Init)\n"
                )
            self.run_pnpm(["install", "--lockfile-only", "--store-dir", str(work / "store")], work, env)
            lock = (work / "pnpm-lock.yaml").read_bytes()
            self.assertFalse(list(work.rglob("native_probe.node")))
            output = self.run_pnpm(
                ["install", "--frozen-lockfile", "--store-dir", str(work / "store")], work, env
            )
            self.assertEqual((work / "pnpm-lock.yaml").read_bytes(), lock)
            self.assertIn(str(self.payload / "node_modules/node-gyp/gyp/gyp_main.py"), output)
            self.assertTrue((work / "node_modules/native-allowed/build/Release/native_probe.node").is_file())
            self.assertTrue((work / "node_modules/native-denied/package.json").is_file())
            self.assertFalse((work / "node_modules/native-denied/build").exists())
            actual = subprocess.check_output(
                [str(node), "-p", "require('./node_modules/native-allowed/build/Release/native_probe.node').value"],
                cwd=work,
                text=True,
                timeout=COMMAND_TIMEOUT_SECONDS,
            )
            self.assertEqual(actual.strip(), "42")


if __name__ == "__main__":
    unittest.main()
