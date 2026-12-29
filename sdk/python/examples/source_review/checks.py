"""A fresh drive per example on the SDK tests' temporary loopback server."""

from __future__ import annotations

import json
from typing import Any

from cli_support import CliCase
from bonito_drive import Drive, Entry, InputState


def version(entry: Entry | None) -> tuple[str, int] | None:
    return (entry.id, entry.rev) if entry else None


def wire_version(entry: dict[str, Any] | None) -> tuple[str, int] | None:
    return (entry["id"], entry["rev"]) if entry else None


class ReviewCase(CliCase):
    def setUp(self) -> None:
        super().setUp()
        self.cli_env["BONITO_SESSION"] = "audit"

    def review(
        self, target: str | Entry, text: str, *sources: Entry,
        drive: Drive | None = None, exec: bool | None = None,
    ) -> Entry:
        """Pin the reads and write only the report in this change."""
        worker = drive or self.drive
        with worker.change("Review source revisions") as change:
            change.record_reads(*sources)
            change.write(target, text, exec=exec)
        if change.result is None:
            self.fail("The report was not committed")
        return change.result.results[0].entry

    def check(
        self, report: Entry, *inputs: tuple[Entry, Entry | None, InputState],
        writer: Entry | None = None, reads: tuple[Entry, ...] | None = None, quiet: bool = False,
    ) -> None:
        """Check the live file, its content writer and every input, including old revisions."""
        writer = writer or report
        self.assertEqual(version(self.drive.stat(report.path)), version(report))
        self.assertEqual(writer.id, report.id)
        changed = any(state != "current" for _, _, state in inputs)
        expected = sorted(
            ((now or read).path, read.id, read.rev, state, version(now))
            for read, now, state in inputs
        )
        if reads is None:
            reads = tuple(read for read, _, _ in inputs)
        refs = [version(read) for read in reads]

        origin = self.drive.inputs(report)
        self.assertFalse(origin.incomplete)
        self.assertEqual(version(origin.entry), version(writer))
        self.assertEqual(origin.entry.path, writer.path)
        if origin.commit is None:
            self.fail("Missing content writer")
        self.assertEqual(origin.commit.seq, writer.rev)
        self.assertEqual(origin.commit.actor, writer.actor)
        self.assertEqual([(r.id, r.rev) for r in origin.commit.reads], refs)
        self.assertEqual([(i.path, i.id, i.rev, i.state, version(i.now)) for i in origin.inputs], expected)
        self.assertIs(origin.changed, changed)

        history = json.loads(self.cli("history", "--inputs", "--json", report.path))
        self.assertFalse(history.get("incomplete", False))
        self.assertEqual(wire_version(history["entry"]), version(writer))
        self.assertEqual(history["commit"]["seq"], writer.rev)
        self.assertEqual(history["commit"]["actor"].get("session", ""), writer.actor.session)
        self.assertEqual([wire_version(r) for r in history["commit"]["reads"]], refs)
        self.assertEqual([
            (i["path"], i["id"], i["rev"], i["state"], wire_version(i.get("now")))
            for i in history["inputs"]
        ], expected)
        self.assertIs(history["changed"], changed)

        # History identifies the content writer at its original path. The stale
        # listing points to the live file even when its path has changed.
        self.assertEqual(history["entry"]["path"], writer.path)
        listed = {**history, "entry": {**history["entry"], "path": report.path}}
        for flags, visible in [(("--all",), changed), ((), changed and not quiet)]:
            rows = [json.loads(line) for line in self.cli("stale", "--json", *flags).splitlines()]
            self.assertEqual(rows, [listed] if visible else [], f"stale {flags} for {report.path}")
        if changed:
            by_path = self.cli("stale", "--all", "--json", report.path)
            self.assertEqual(json.loads(by_path), listed)

        state = "stale" if changed else "current"
        if quiet:
            state += " (--all only)"
        print(f"{report.path} {report.id}@{report.rev} writer={writer.rev} {state}")
        for path, item_id, rev, status, current in expected:
            latest = f"{current[0]}@{current[1]}" if current else "absent"
            print(f"  {path} read={item_id}@{rev} now={latest} {status}", flush=True)
