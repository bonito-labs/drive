"""Exercise the public package without the test harness or an installed copy."""

import subprocess
import sys
import tempfile
import unittest
from pathlib import Path


class Import(unittest.TestCase):
    def test_isolated_import_and_annotations(self) -> None:
        src = Path(__file__).resolve().parents[1] / "src"
        code = """
import sys
from importlib.resources import files
from pathlib import Path
from typing import get_type_hints

src = Path(sys.argv[1])
sys.path.insert(0, str(src))
import bonito_drive as sdk

assert Path(sdk.__file__).resolve() == src / "bonito_drive" / "__init__.py"
assert files(sdk).joinpath("py.typed").is_file()
public = {}
exec("from bonito_drive import *", public)
del public["__builtins__"]
assert len(public) == len(sdk.__all__)
assert set(public) == set(sdk.__all__)
assert all(value is getattr(sdk, name) for name, value in public.items())
assert get_type_hints(sdk.BonitoError.__init__)["current"] == sdk.Entry | None
assert "buffer" in get_type_hints(sdk.FileReader.readinto)
print(sdk.Invalid(sys.argv[2]), end="")
"""
        message = "résumé 日本 🚀"
        with tempfile.TemporaryDirectory(prefix="bonito SDK 日本 ") as folder:
            result = subprocess.run(
                [sys.executable, "-I", "-S", "-B", "-X", "utf8=1", "-c", code, str(src), message],
                cwd=folder, capture_output=True, timeout=20,
            )
        self.assertEqual(result.returncode, 0, result.stderr.decode("utf-8", errors="replace"))
        self.assertEqual(result.stdout, f"invalid: {message}".encode("utf-8"))
