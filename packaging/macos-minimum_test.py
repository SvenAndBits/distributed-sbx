#!/usr/bin/env python3
"""Linux-readable checks for the Mac support and native deployment minimum."""

import importlib.util
import io
import json
from pathlib import Path
import struct
import subprocess
import tarfile
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
SPEC = importlib.util.spec_from_file_location(
    "tarball_platform", ROOT / "packaging/tarball-platform-verify.py"
)
PLATFORM = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(PLATFORM)


class MacOSMinimumTests(unittest.TestCase):
    def macho(
        self,
        commands,
        arch="arm64",
        success=True,
        require=True,
        message="deployment target of 26.0",
    ):
        cpu = {"arm64": 0x0100000C, "amd64": 0x01000007}[arch]
        header = struct.pack(
            "<8I", 0xFEEDFACF, cpu, 0, 2, len(commands), sum(map(len, commands)), 0, 0
        )
        with tempfile.TemporaryDirectory() as tmp:
            binary = Path(tmp) / "native"
            binary.write_bytes(header + b"".join(commands))
            args = ["python3", str(ROOT / "packaging/macho-check.py"), str(binary), arch]
            if require:
                args.append("--require-macos26")
            result = subprocess.run(args, capture_output=True, text=True, check=False)
        self.assertEqual(result.returncode == 0, success, result.stdout + result.stderr)
        if not success:
            self.assertIn(message, result.stderr)

    def test_native_deployment_target(self):
        for arch in ("arm64", "amd64"):
            for command in (0x24, 0x32):
                for version in (11 << 16, 25 << 16, 26 << 16, (26 << 16) + 256, 27 << 16):
                    with self.subTest(arch=arch, command=command, version=version):
                        if command == 0x32:
                            load = struct.pack("<6I", command, 24, 1, version, 27 << 16, 0)
                        else:
                            load = struct.pack("<4I", command, 16, version, 27 << 16)
                        self.macho([load], arch, success=version == 26 << 16)

    def test_missing_duplicate_and_nonmac_targets(self):
        mac = struct.pack("<6I", 0x32, 24, 1, 26 << 16, 27 << 16, 0)
        ios = struct.pack("<6I", 0x32, 24, 2, 26 << 16, 27 << 16, 0)
        for commands in ([], [mac, mac], [ios]):
            with self.subTest(commands=commands):
                self.macho(commands, success=False)

    def test_runtime_checks_do_not_inherit_component_floor(self):
        self.macho([], require=False)

    def test_truncated_version_metadata(self):
        for command, name in ((0x24, "LC_VERSION_MIN_MACOSX"), (0x32, "LC_BUILD_VERSION")):
            with self.subTest(command=command):
                self.macho(
                    [struct.pack("<2I", command, 8)],
                    success=False,
                    message=f"truncated {name}",
                )

    def dylib_check(self, padding, zerofill_at=None):
        """Run macho-check.py on libkrunfw.5.dylib with `padding` spare header bytes."""
        name = b"libkrunfw.5.dylib\0"
        name += b"\0" * (-len(name) % 8)
        identity = struct.pack("<6I", 0x0D, 24 + len(name), 24, 0, 0, 0) + name
        sections = [(b"__text", 8, 0)]
        if zerofill_at is not None:
            sections.insert(0, (b"__bss", 8, 0x01))
        commands_size = len(identity) + 72 + 80 * len(sections)
        text_offset = 32 + commands_size + padding
        segment = struct.pack(
            "<2I16s4Q4I", 0x19, 72 + 80 * len(sections), b"__TEXT", 0, 0, 0, 0, 0, 0,
            len(sections), 0,
        )
        for section, size, flags in sections:
            offset = zerofill_at if flags else text_offset
            segment += struct.pack(
                "<16s16s2Q8I", section, b"__TEXT", 0, size, offset, 0, 0, 0, flags, 0, 0, 0
            )
        header = struct.pack("<8I", 0xFEEDFACF, 0x0100000C, 0, 6, 2, commands_size, 0, 0)
        with tempfile.TemporaryDirectory() as tmp:
            binary = Path(tmp) / "libkrunfw.5.dylib"
            binary.write_bytes(header + identity + segment + b"\0" * (padding + 8))
            return subprocess.run(
                ["python3", str(ROOT / "packaging/macho-check.py"), str(binary), "arm64"],
                capture_output=True,
                text=True,
                check=False,
            )

    def test_dylib_header_fits_homebrew_install_name(self):
        # The v0.7.13-gitii.3 libkrunfw: a 48-byte LC_ID_DYLIB and 32 spare bytes,
        # where the opt path Homebrew writes needs a 104-byte command.
        short = self.dylib_check(32)
        self.assertEqual(short.returncode, 1, short.stdout)
        self.assertIn("24 bytes too little Mach-O header space", short.stderr)
        fits = self.dylib_check(56)
        self.assertEqual(fits.returncode, 0, fits.stderr)

    def test_zerofill_section_does_not_end_the_header(self):
        result = self.dylib_check(56, zerofill_at=0)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_sources_declare_same_minimum(self):
        for script in ("darwin-hubd.sh", "sandbox-node.sh"):
            self.assertIn(
                "export MACOSX_DEPLOYMENT_TARGET=26.0",
                (ROOT / "packaging" / script).read_text(),
            )
        app = json.loads((ROOT / "app/package.json").read_text())
        self.assertEqual(app["build"]["mac"]["minimumSystemVersion"], "26.0")
        support = json.loads((ROOT / "packaging/darwin-support.json").read_text())
        self.assertEqual(support, {"os": "darwin", "minimumSystemVersion": "26.0"})

    def tarball(self, records):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "distributed-doctor_0.0.0_darwin_arm64.tar.gz"
            with tarfile.open(path, "w:gz") as archive:
                for name, support in records:
                    data = json.dumps(support).encode()
                    member = tarfile.TarInfo(name)
                    member.size = len(data)
                    archive.addfile(member, io.BytesIO(data))
            PLATFORM.verify(path)

    def test_tarball_support_metadata(self):
        support = {"os": "darwin", "minimumSystemVersion": "26.0"}
        for name in ("distributed-platform.json", "./distributed-platform.json"):
            self.tarball([(name, support)])
        for records in (
            [],
            [("distributed-platform.json", {"os": "darwin", "minimumSystemVersion": "11.0"})],
            [("distributed-platform.json", support)] * 2,
        ):
            with self.subTest(records=records), self.assertRaises(ValueError):
                self.tarball(records)


if __name__ == "__main__":
    unittest.main()
