"""Check the standalone SDK examples with Python's script path disabled."""

from pathlib import Path
import subprocess
import sys
import unittest


EXAMPLES = Path(__file__).resolve().parents[1] / "examples"


class ExampleDocs(unittest.TestCase):
    def test_example_imports_in_isolated_python(self) -> None:
        # Load each entry point without invoking main or starting a server.
        for script in ("order_handoff/smoke.py", "report_review/run_review.py", "job_review/pilot.py"):
            with self.subTest(script=script):
                result = subprocess.run(
                    [
                        sys.executable, "-I", "-S", "-B", "-X", "utf8",
                        "-c", "import runpy, sys; runpy.run_path(sys.argv[1])",
                        str(EXAMPLES / script),
                    ],
                    capture_output=True, encoding="utf-8", timeout=30,
                )
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
