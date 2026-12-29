"""Run the documented source-review example with an isolated Python process."""

import os
from pathlib import Path
import subprocess
import sys
import unittest

from support import QUICK, binary


class SourceReviewExample(unittest.TestCase):
    def test_source_review(self) -> None:
        script = Path(__file__).resolve().parents[1] / "examples" / "source_review" / "run.py"
        names = ["summary", "same_session"] if QUICK else []
        result = subprocess.run(
            [sys.executable, "-I", "-S", "-B", "-X", "utf8", str(script), *names],
            env=dict(os.environ, BONITO_BIN=binary()), capture_output=True, encoding="utf-8", timeout=180,
        )
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("summary.md", result.stdout)
        self.assertIn("stale (--all only)", result.stdout)
