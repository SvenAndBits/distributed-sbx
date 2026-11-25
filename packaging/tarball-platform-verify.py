#!/usr/bin/env python3
"""Verify the support minimum shipped in each Mac release tarball."""

import json
import sys
import tarfile


def verify(path):
    with tarfile.open(path, "r:gz") as archive:
        metadata = [
            member
            for member in archive.getmembers()
            if member.name.removeprefix("./") == "distributed-platform.json"
        ]
        # Missing or conflicting support declarations must fail packaging.
        if len(metadata) != 1 or not metadata[0].isfile():
            raise ValueError(f"{path}: expected one distributed-platform.json file")
        with archive.extractfile(metadata[0]) as handle:
            support = json.load(handle)
        if support != {"os": "darwin", "minimumSystemVersion": "26.0"}:
            raise ValueError(f"{path}: expected macOS support minimum 26.0, got {support}")


if __name__ == "__main__":
    if len(sys.argv) < 2:
        sys.exit("usage: tarball-platform-verify.py <darwin-tarball> [...]")
    for tarball in sys.argv[1:]:
        verify(tarball)
