"""Reviewed Undo previews, explicit confirmation, and partial failure details."""

from __future__ import annotations

import contextlib
import dataclasses
import http.server
import io
import json
import os
import pathlib
import textwrap
import threading
import unittest
from datetime import datetime, timedelta, timezone
from unittest import mock

from support import Case

import bonito_drive
from bonito_drive import (
    Invalid,
    Stale,
    Unavailable,
    UndoPreview,
    UndoResult,
    UndoStep,
)
from bonito_drive._types import parse


class StubUndoServer:
    """Loopback HTTP server that records POST /undo bodies and replies with scripted JSON."""

    def __init__(self, test: unittest.TestCase) -> None:
        self.requests: list[dict[str, object]] = []
        self.status = 200
        self.payload: object = {}
        stub = self

        class Handler(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, *_: object) -> None:
                pass

            def do_GET(self) -> None:
                data = json.dumps({
                    "id": "d1", "name": "stub", "seq": 4, "epoch": "e1",
                    "write": True, "limits": {},
                }).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_POST(self) -> None:
                length = int(self.headers.get("Content-Length", 0))
                raw = self.rfile.read(length)
                stub.requests.append({
                    "path": self.path,
                    "session": self.headers.get("Bonito-Session", ""),
                    "body": json.loads(raw),
                })
                data = json.dumps(stub.payload).encode()
                self.send_response(stub.status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{server.server_address[1]}"
        threading.Thread(target=server.serve_forever, args=(0.05,), daemon=True).start()
        test.addCleanup(server.server_close)
        test.addCleanup(server.shutdown)


class UndoFlow(Case):
    def test_ordinary_preview_is_read_only_and_apply_preserves_ids_and_bytes(self) -> None:
        first = self.drive.write("notes/report.md", b"alpha\n\x00beta").entry
        updated = self.drive.write(first, b"gamma\n\x00delta").entry
        edit_seq = updated.rev
        before = self.drive.info().seq

        preview = self.drive.preview_undo([edit_seq])
        self.assertEqual(self.drive.info().seq, before)
        self.assertEqual(preview.seqs, (edit_seq,))
        self.assertTrue(preview.review)
        self.assertEqual(preview.left, ())
        self.assertEqual(len(preview.done), 1)
        self.assertEqual((preview.done[0].id, preview.done[0].path, preview.done[0].action), (first.id, "notes/report.md", "reverted"))

        result = self.drive.undo(preview, message="revert report")
        self.assertIsInstance(result, UndoResult)
        self.assertEqual(result.seqs, (edit_seq,))
        self.assertEqual(len(result.commits), 1)
        self.assertEqual(result.done, preview.done)
        self.assertEqual(result.left, ())

        after = self.drive.stat("notes/report.md")
        self.assertEqual(after.id, first.id)
        self.assertEqual(self.drive.read_bytes(after), b"alpha\n\x00beta")
        events = list(self.drive.history("notes/report.md"))
        self.assertEqual(events[0].seq, result.commits[0])
        self.assertEqual(events[0].message, "revert report")
        self.assertTrue(events[0].undo)

        # Taking back the undo restores the exact ID and edited bytes.
        take_back = self.drive.preview_undo(result.commits)
        self.assertEqual(self.drive.info().seq, result.commits[0])
        restored = self.drive.undo(take_back)
        self.assertEqual(len(restored.commits), 1)
        final = self.drive.stat("notes/report.md")
        self.assertEqual(final.id, first.id)
        self.assertEqual(self.drive.read_bytes(final), b"gamma\n\x00delta")

    def test_stale_preview_is_rejected_without_writes_and_unrelated_edit_is_allowed(self) -> None:
        entry = self.drive.write("draft.md", "one").entry
        move_seq = self.drive.move(entry, "published.md").entry.rev

        preview = self.drive.preview_undo([move_seq])
        self.assertEqual(preview.done[0].action, "moved")

        self.drive.write("unrelated.md", "keep")
        self.assertEqual(self.drive.preview_undo([move_seq]).review, preview.review)
        # Editing the file that would be moved invalidates the review.
        self.drive.write(self.drive.stat("published.md"), "two")
        seq_after_edit = self.drive.info().seq

        with self.assertRaises(Stale) as caught:
            self.drive.undo(preview)
        self.assertEqual(caught.exception.code, "stale")
        self.assertEqual(caught.exception.completed, 0)
        self.assertEqual(caught.exception.commits, ())
        self.assertIn("Review it again", caught.exception.message)
        self.assertEqual(self.drive.info().seq, seq_after_edit)
        self.assertEqual(self.drive.read_text("published.md"), "two")
        self.assertEqual(self.drive.read_text("unrelated.md"), "keep")

        fresh = self.drive.preview_undo([move_seq])
        self.drive.write("elsewhere.md", "new")
        self.drive.undo(fresh)
        self.assertEqual(self.drive.read_text("draft.md"), "two")
        self.assertEqual(self.drive.read_text("elsewhere.md"), "new")

    def test_preview_cannot_be_applied_to_another_drive(self) -> None:
        file = self.drive.write("report.txt", "keep").entry
        preview = self.drive.preview_undo([file.rev])
        self.assertEqual(preview.drive_id, self.drive.id)
        self.account.create_drive(self.name + "-other")
        with self.account.open(self.name + "-other") as other:
            other.write("report.txt", "keep")
            with mock.patch.object(other._client, "json") as request:
                with self.assertRaisesRegex(Invalid, "different drive"):
                    other.undo(preview)
                request.assert_not_called()
            self.assertEqual(other.read_text("report.txt"), "keep")
        self.assertEqual(self.drive.read_text("report.txt"), "keep")

    def test_session_and_folder_preview_pin_exact_commits_and_scope(self) -> None:
        agent = self.connect(session="agent-1")
        with agent.change("batch one") as c:
            c.write("a/keep.md", "inside")
            c.write("b/other.md", "outside")
        first_seq = c.result.seq if c.result else 0
        self.assertGreater(first_seq, 0)

        # Scope by session and folder, then let the same session save more later.
        preview = self.drive.preview_undo(session="agent-1", folder="a")
        self.assertEqual(preview.seqs, (first_seq,))
        self.assertEqual(preview.session, "agent-1")
        self.assertEqual(preview.folder, "a")
        self.assertEqual([s.path for s in preview.done], ["a", "a/keep.md"])
        self.assertTrue(preview.scope)

        # Writing another file inside folder "a" invalidates deleting "a".
        later_in_a = agent.write("a/later.md", "newer").entry
        with self.assertRaises(Stale):
            self.drive.undo(preview)

        # Pre-existing folder "a" lets later saves in "a" stay while pinning exact commits.
        self.drive.delete("a")
        self.drive.delete("b")
        self.drive.mkdir("a")
        self.drive.mkdir("b")
        with agent.change("batch two") as c2:
            c2.write("a/keep.md", "inside")
            c2.write("b/other.md", "outside")
        second_seq = c2.result.seq if c2.result else 0
        self.assertGreater(second_seq, 0)

        pinned = self.drive.preview_undo(session="agent-1", folder="a")
        self.assertEqual([s.path for s in pinned.done], ["a/keep.md"])
        self.assertIn(second_seq, pinned.seqs)
        # Tampering with the folder scope invalidates the review token.
        with self.assertRaises(Stale):
            self.drive.undo(dataclasses.replace(pinned, folder=""))
        self.assertEqual(self.drive.info().seq, second_seq)
        # Another file saved by the same session later is not pulled into the undo.
        later = agent.write("a/extra.md", "extra").entry
        result = self.drive.undo(pinned)
        self.assertEqual(result.seqs, pinned.seqs)
        self.assertEqual([s.path for s in result.done], ["a/keep.md"])
        self.assertEqual(self.drive.read_text("b/other.md"), "outside")
        self.assertEqual(self.drive.stat("a/extra.md").id, later.id)
        self.assertEqual(self.drive.read_text("a/extra.md"), "extra")
        self.assertNotEqual(later_in_a.id, later.id)

    def test_user_label_and_since_preview(self) -> None:
        token = self.account.create_token("bot", self.name, kind="sandbox", write=True, ttl=timedelta(hours=1))
        bot = self.connect(token=token.secret)
        start = datetime.now(timezone.utc) - timedelta(minutes=1)
        made = bot.write("bot.md", "hello").entry
        me = self.account.me()

        preview = self.drive.preview_undo(user=me.user.id, label="bot", since=start)
        self.assertEqual(preview.seqs, (made.rev,))
        self.assertEqual(preview.since, start)
        self.assertEqual(preview.label, "bot")
        applied = self.drive.undo(preview)
        self.assertEqual(applied.seqs, (made.rev,))
        self.assertEqual(list(self.drive.list()), [])

    def test_repeat_undo_after_take_back_warns_on_fresh_preview(self) -> None:
        file = self.drive.write("report.txt", "first").entry
        first = self.drive.undo(self.drive.preview_undo([file.rev]))
        self.drive.undo(self.drive.preview_undo(first.commits))
        fresh = self.drive.preview_undo([file.rev])
        self.assertIn("brought back", fresh.scope)
        again = self.drive.undo(fresh)
        self.assertEqual(len(again.commits), 1)
        self.assertEqual(list(self.drive.list()), [])

    def test_invalid_inputs_and_blind_writes_are_refused_locally(self) -> None:
        with self.assertRaises(Invalid):
            self.drive.preview_undo()
        with self.assertRaises(Invalid):
            self.drive.preview_undo("12")  # type: ignore[arg-type]
        for bad in ([0], [-1], [True]):
            with self.assertRaises(Invalid):
                self.drive.preview_undo(bad)
        with self.assertRaises(Invalid):
            self.drive.preview_undo([1], since=datetime(2026, 1, 1, 12, 0))
        with self.assertRaises(Invalid):
            self.drive.undo([1])  # type: ignore[arg-type]
        with self.assertRaises(Invalid):
            self.drive.undo(UndoPreview(seqs=(1,), drive_id=self.drive.id))
        with self.assertRaises(Invalid):
            self.drive.undo(UndoPreview(seqs=(1,), review="   ", drive_id=self.drive.id))
        with self.assertRaises(Invalid):
            self.drive.undo(UndoPreview(review="abc", drive_id=self.drive.id))
        with self.assertRaises(Invalid):
            self.drive.undo(UndoPreview(seqs=(True,), review="abc", drive_id=self.drive.id))
        self.assertEqual(self.drive.info().seq, 0)

    def test_readme_example_runs(self) -> None:
        self.drive.write("notes/report.md", "v1\n")
        self.drive.write(self.drive.stat("notes/report.md"), "v2\n")
        readme = (pathlib.Path(__file__).resolve().parents[1] / "README.md").read_text(encoding="utf-8")
        section = readme.split("## Review an undo\n", 1)[1].split("\n## ", 1)[0]
        code = textwrap.dedent(section.split("```python\n", 1)[1].split("\n```", 1)[0])
        env = {"BONITO_URL": self.server.url, "BONITO_TOKEN": self.server.token, "BONITO_DRIVE": self.name}
        with mock.patch.dict(os.environ, env), contextlib.redirect_stdout(io.StringIO()) as out:
            with mock.patch("builtins.input", return_value=""):
                exec(code, {})
            self.assertIn("notes/report.md", out.getvalue())
            self.assertEqual(self.drive.info().seq, 2)
            with mock.patch("builtins.input", return_value="y"):
                exec(code, {})
        self.assertIn("Saved undo in commits (3,)", out.getvalue())
        self.assertEqual(self.drive.read_text("notes/report.md"), "v1\n")

    def test_undo_is_not_retried_on_503_or_drop(self) -> None:
        first = self.drive.write("once.txt", "keep").entry
        preview = self.drive.preview_undo([first.rev])
        proxy = self.proxy()
        writer = self.connect(proxy.url, patience=5.0)
        proxy.fault = lambda m, p: "503" if p.endswith("/undo") else None
        with self.assertRaises(Unavailable) as caught:
            writer.undo(preview)
        self.assertIn("503", caught.exception.message)
        self.assertEqual(sum(1 for _, p in proxy.seen if p.endswith("/undo")), 1)
        self.assertEqual(list(self.drive.list()), [])

        second = self.drive.write("twice.txt", "keep").entry
        drop_preview = self.drive.preview_undo([second.rev])
        proxy.seen.clear()
        proxy.fault = lambda m, p: "drop" if p.endswith("/undo") else None
        with self.assertRaises(Unavailable) as dropped:
            writer.undo(drop_preview)
        self.assertIn("may or may not be saved", dropped.exception.message)
        self.assertEqual(sum(1 for _, p in proxy.seen if p.endswith("/undo")), 1)
        self.assertEqual(list(self.drive.list()), [])

    def test_multi_batch_undo_over_1000_files(self) -> None:
        with self.drive.change("batch 1") as c1:
            for i in range(1000):
                c1.write(f"f{i:04d}.txt", f"v{i}")
        with self.drive.change("batch 2") as c2:
            for i in range(1000, 1007):
                c2.write(f"f{i:04d}.txt", f"v{i}")
        assert c1.result is not None and c2.result is not None
        preview = self.drive.preview_undo([c1.result.seq, c2.result.seq])
        self.assertEqual(len(preview.done), 1007)
        self.assertEqual(self.drive.info().seq, c2.result.seq)

        applied = self.drive.undo(preview)
        self.assertEqual(len(applied.commits), 2)
        self.assertEqual(len(applied.done), 1007)
        self.assertEqual(list(self.drive.list()), [])

        back = self.drive.undo(self.drive.preview_undo(applied.commits))
        self.assertEqual(len(back.commits), 2)
        self.assertEqual(self.drive.read_text("f0000.txt"), "v0")
        self.assertEqual(self.drive.read_text("f1006.txt"), "v1006")


class UndoWireCompatibility(unittest.TestCase):
    def test_partial_409_and_503_preserve_completed_and_commits_without_retry(self) -> None:
        stub = StubUndoServer(self)
        drive = bonito_drive.connect(stub.url, "bon_test", "d1", session="s-undo", patience=5.0)
        self.addCleanup(drive.close)
        preview = UndoPreview(seqs=(1, 2), review="rev-hash", folder="sub", drive_id=drive.id)

        stub.status = 409
        stub.payload = {
            "error": {
                "code": "stale",
                "message": "Undo stopped after completing 1000 of the reviewed items. This undo changed since the preview. Review it again before continuing.",
            },
            "completed": 1000,
            "commits": [3],
        }
        with self.assertRaises(Stale) as stale_err:
            drive.undo(preview, message="cleanup")
        self.assertEqual(stale_err.exception.completed, 1000)
        self.assertEqual(stale_err.exception.commits, (3,))
        self.assertIn("1000", stale_err.exception.message)
        self.assertEqual(len(stub.requests), 1)
        self.assertEqual(stub.requests[0]["session"], "s-undo")
        self.assertEqual(
            stub.requests[0]["body"],
            {"seqs": [1, 2], "dry_run": False, "review": "rev-hash", "folder": "sub", "message": "cleanup"},
        )

        stub.status = 503
        stub.payload = {
            "error": {
                "code": "unavailable",
                "message": "Undo stopped after completing 1000 of the reviewed items. Stopped before the next commit.",
            },
            "completed": 1000,
            "commits": [3],
        }
        with self.assertRaises(Unavailable) as unavail_err:
            drive.undo(preview)
        self.assertEqual(unavail_err.exception.completed, 1000)
        self.assertEqual(unavail_err.exception.commits, (3,))
        self.assertIn("Stopped before the next commit.", unavail_err.exception.message)
        self.assertEqual(len(stub.requests), 2)

    def test_missing_and_malformed_fields_stay_compatible(self) -> None:
        stub = StubUndoServer(self)
        drive = bonito_drive.connect(stub.url, "bon_test", "d1", patience=0)
        self.addCleanup(drive.close)

        # Older server omits review and optional step/result fields.
        stub.status = 200
        stub.payload = {"seqs": [1], "done": [{"id": "e1", "path": "a.txt", "action": "deleted"}], "left": None}
        preview = drive.preview_undo([1])
        self.assertEqual(preview.review, "")
        self.assertEqual(preview.scope, "")
        self.assertEqual(preview.left, ())
        self.assertEqual(preview.done, (UndoStep(id="e1", path="a.txt", action="deleted"),))
        with self.assertRaises(Invalid):
            drive.undo(preview)
        self.assertEqual(len(stub.requests), 1)

        # Malformed optional partial-progress fields must not hide a Stale refusal.
        stub.status = 409
        stub.payload = {
            "error": {"code": "stale", "message": "changed"},
            "completed": True,
            "commits": [3, "bad", True, -1, 0],
        }
        with self.assertRaises(Stale) as caught:
            drive.undo(dataclasses.replace(preview, review="abc"))
        self.assertEqual(caught.exception.completed, 0)
        self.assertEqual(caught.exception.commits, (3,))

        empty = parse(UndoResult, {})
        self.assertEqual(empty, UndoResult())


if __name__ == "__main__":
    unittest.main()
