"""Run the migration guide's Python blocks on separate disposable drives."""

from __future__ import annotations

from collections.abc import Callable, Iterator
from contextlib import contextmanager
import inspect
from pathlib import Path
import sys
from typing import Any
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
from support import Case
import bonito_drive as bd


GUIDE = Path(__file__).resolve().parents[1] / "MIGRATION.md"


def signature(name: str) -> str:
    """The guide shows bound calls, defaults, keyword-only arguments and return types."""
    method: object = bd
    for part in name.split("."):
        method = getattr(method, part)
    if not callable(method):
        raise AssertionError(f"{name} is not callable")
    sig = inspect.signature(method)
    params = [p.replace(annotation=p.empty) for p in sig.parameters.values() if p.name != "self"]
    call = sig.replace(parameters=params, return_annotation=sig.empty)
    return f"{name}{call} -> {sig.return_annotation}"


def example(title: str) -> Callable[[Migration], None]:
    def run(self: Migration) -> None:
        self.assertTrue(__debug__, "Run the guide without -O so the examples check their results.")
        guide = GUIDE.read_text(encoding="utf-8")
        heading = f"\n## {title}\n"
        self.assertEqual(guide.count(heading), 1, title)
        before, section = guide.split(heading)
        section = section.split("\n## ", 1)[0]
        calls = section.split("```text\n", 1)[1].split("\n```", 1)[0]
        self.assertTrue(calls.strip(), f"Missing signatures for {title}")
        for call in calls.splitlines():
            self.assertEqual(call, signature(call.partition("(")[0]))

        # Keep traceback line numbers in the Markdown file.
        intro, block = section.split("```python\n")
        source = block.split("\n```", 1)[0]
        self.assertTrue(source.strip(), f"Missing example for {title}")
        offset = (before + heading + intro).count("\n") + 1
        code = compile("\n" * offset + source, str(GUIDE), "exec")
        exec(code, {"drive": self.drive, "case": self, "bd": bd, "expect": self.expect})

    return run


class Migration(Case):
    @contextmanager
    def expect(self, kind: type[bd.BonitoError], code: str, message: str | None = None) -> Iterator[Any]:
        with self.assertRaises(kind) as caught:
            yield caught
        error = caught.exception
        self.assertIs(type(error), kind)
        self.assertEqual(error.code, code)
        if message is not None:
            self.assertEqual(error.message, message)

    test_upload = example("Upload")
    test_change = example("Change")
    test_approval = example("Approval")
    test_guarded_edit = example("Guarded edit")
    test_append = example("Append")
    test_watch = example("Watch")
    test_folder_snapshot = example("Folder snapshot")
    test_list = example("List")
    test_restore = example("Restore")
    test_source_reads = example("Source reads")
    test_reviewed_undo = example("Reviewed undo")
    test_reconnect = example("Reconnect")


if __name__ == "__main__":
    unittest.main(verbosity=2)
