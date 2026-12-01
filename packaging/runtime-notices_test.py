"""Tests the licence expression parser of packaging/runtime-notices.py."""

import importlib.util
from pathlib import Path
import unittest

spec = importlib.util.spec_from_file_location(
    "runtime_notices", Path(__file__).resolve().parent / "runtime-notices.py"
)
notices = importlib.util.module_from_spec(spec)
spec.loader.exec_module(notices)


class SpdxTermsTests(unittest.TestCase):
    def test_reads_alternatives_and_conjunctions(self):
        self.assertEqual(notices.spdx_terms("(MIT OR Apache-2.0) AND Unicode-3.0"),
                         [["MIT", "Unicode-3.0"], ["Apache-2.0", "Unicode-3.0"]])
        self.assertEqual(notices.spdx_terms("Apache-2.0/MIT"), [["Apache-2.0"], ["MIT"]])
        self.assertEqual(notices.spdx_terms("Apache-2.0 WITH LLVM-exception OR MIT"),
                         [["Apache-2.0 WITH LLVM-exception"], ["MIT"]])

    def test_reads_lowercase_operators(self):
        self.assertEqual(notices.spdx_terms("MIT and GPL-3.0-only"), [["MIT", "GPL-3.0-only"]])
        self.assertEqual(notices.allowed_terms("x", "MIT and GPL-3.0-only"), [])

    def test_rejects_an_expression_it_does_not_read_completely(self):
        for expr in ("MIT GPL-3.0-only", "MIT) AND GPL-3.0", "MIT OR (GPL-3.0", "", "MIT OR", "MIT WITH"):
            with self.subTest(expr=expr):
                with self.assertRaises(ValueError):
                    notices.spdx_terms(expr)
                self.assertEqual(notices.allowed_terms("x", expr), [])


if __name__ == "__main__":
    unittest.main()
