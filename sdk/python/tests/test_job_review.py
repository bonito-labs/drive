"""Named job review and confirmation against an isolated, real drive."""

from __future__ import annotations

from concurrent.futures import ProcessPoolExecutor
from contextlib import redirect_stdout
from copy import deepcopy
from io import StringIO
import json
from multiprocessing import get_context
import os
from pathlib import Path
import re
import subprocess
import sys

from support import Case, binary
from bonito_drive import Stale, Unavailable, UndoResult, connect

EXAMPLE = Path(__file__).resolve().parents[1] / "examples" / "job_review"
sys.path.insert(0, str(EXAMPLE))
from jobs import Job, Recording, Review, review
from pilot import files, prepare


def reopen(url: str, token: str, drive: str, receipt: str) -> tuple[Review, str]:
    job: Job = json.loads(receipt)
    with connect(url, token, drive) as supervisor, redirect_stdout(StringIO()) as text:
        return review(supervisor, job), text.getvalue()


def confirm(url: str, token: str, drive: str, checked: Review) -> UndoResult | None:
    with connect(url, token, drive, session="supervisor") as supervisor:
        return checked.confirm(supervisor, "undo order-1187")


class JobReview(Case):
    def setUp(self) -> None:
        super().setUp()
        planner = self.account.create_token("Planner", self.name, write=True)
        press = self.account.create_token("Press", self.name, write=True)
        self.agent = self.connect(token=planner.secret, session="morning")
        self.colleague = self.connect(token=press.secret, session="press")
        self.order, self.shift = prepare(self.agent, self.colleague)
        self.moved = self.drive.stat("press/order.txt")

    def assert_private(self, text: str) -> None:
        if "bon_" in text or re.search(r"\b[a-f0-9]{64}\b", text):
            self.fail("Exposed a credential or review mark.")

    def test_session_preview_would_also_trash_the_other_job(self) -> None:
        head = self.drive.info().seq
        packing, shift, edit = self.drive.history(session="morning")
        broad = self.drive.preview_undo(session="morning")
        self.assertEqual(broad.seqs, (edit.seq, shift.seq, packing.seq))
        self.assertIn((shift.entry.id, "deleted"), [(s.id, s.action) for s in broad.done])
        first, last = self.order["saves"]
        self.assertEqual((self.order["start"], self.order["end"]), (edit.prev_rev, packing.seq))
        self.assertEqual((first["seq"], self.shift["saves"][0]["seq"], last["seq"]),
                         (edit.seq, shift.seq, packing.seq))
        self.assertEqual([first["id"], last["id"]], [self.moved.id, packing.entry.id])
        self.assertEqual(first["actor"], self.shift["saves"][0]["actor"])
        self.assertEqual(first["actor"]["label"], "Planner")
        self.assertEqual(first["actor"]["session"], "morning")
        self.assertEqual(first["inputs"], [{"id": self.moved.id, "rev": edit.prev_rev}])
        self.assertEqual(last["inputs"], [{"id": self.moved.id, "rev": edit.entry.rev}])
        self.assertEqual(self.shift["saves"][0]["inputs"], [])
        self.assertEqual(self.drive.info().seq, head)

    def test_review_confirmation_and_replay_from_fresh_processes(self) -> None:
        head = self.drive.info().seq
        before = files(self.drive)
        replacement = self.drive.stat("order.txt")
        self.assertNotEqual(replacement.id, self.moved.id)
        self.assertEqual(before["order.txt"][1], before["press/order.txt"][1])
        self.assertEqual(before["press/order.txt"][1], b"order: 1187\nquantity: 1400\npaper: cotton\nfinish: foil\n")
        self.assertEqual(before["shift.txt"][1], b"Press warmup complete.\n")
        self.assertEqual(before["packing.txt"][1], b"Pack 1400 copies for order 1187.\n")

        packing, shift, edit = self.drive.history(session="morning")
        receipt = json.dumps(self.order)
        with redirect_stdout(StringIO()):
            original = review(self.drive, self.order)
        # Spawn clean interpreters. Only the trusted process pipe carries the private review.
        args = self.server.url, self.server.token, self.drive.id
        with ProcessPoolExecutor(1, mp_context=get_context("spawn")) as worker:
            checked, output = worker.submit(reopen, *args, receipt).result(timeout=30)
        self.assert_private(receipt + output)
        self.assertTrue(checked.plan == original.plan)
        self.assertEqual(checked.plan.seqs, (edit.seq, packing.seq))
        self.assertEqual({s.id for s in checked.plan.done}, {self.moved.id, packing.entry.id})
        self.assertIn("press/order.txt", output)
        self.assertNotIn("shift.txt", output)
        self.assertEqual(self.drive.info().seq, head)
        with ProcessPoolExecutor(1, mp_context=get_context("spawn")) as worker:
            result = worker.submit(confirm, *args, checked).result(timeout=30)
        assert result is not None
        self.assertEqual(result.seqs, (edit.seq, packing.seq))
        self.assertEqual(self.drive.stat("order.txt"), replacement)
        self.assertEqual(self.drive.stat("shift.txt"), shift.entry)
        del before["packing.txt"]
        before["press/order.txt"] = self.moved.id, b"order: 1187\nquantity: 400\npaper: cotton\nfinish: foil\n"
        self.assertEqual(files(self.drive), before)
        undo = self.drive.inputs("press/order.txt").commit
        assert undo is not None
        self.assertEqual((undo.seq, undo.undoes, undo.actor.session), (result.commits[0], result.seqs, "supervisor"))
        # A second interpreter must not turn a replay into a new operation.
        with ProcessPoolExecutor(1, mp_context=get_context("spawn")) as worker, self.assertRaises(Stale):
            worker.submit(confirm, *args, checked).result(timeout=30)
        self.assertEqual(self.drive.info().seq, undo.seq)
        self.assertEqual(files(self.drive), before)

    def test_cancel_and_select_the_other_job(self) -> None:
        before, head = files(self.drive), self.drive.info().seq
        with redirect_stdout(StringIO()):
            checked = review(self.drive, self.shift)
        for wrong in ("", "yes", "undo order-1187"):
            self.assertIsNone(checked.confirm(self.drive, wrong))
        self.assertEqual(self.drive.info().seq, head)
        later = self.agent.write("later.txt", "Unrelated work.\n").entry
        before[later.path] = later.id, b"Unrelated work.\n"
        result = checked.confirm(self.drive, "undo shift-note")
        assert result is not None
        self.assertEqual(result.seqs, (self.shift["saves"][0]["seq"],))
        del before["shift.txt"]
        self.assertEqual(files(self.drive), before)

    def test_stale_then_overlapping_edit_stops_the_entire_job(self) -> None:
        with redirect_stdout(StringIO()):
            checked = review(self.drive, self.order)
        self.colleague.edit(self.moved, "quantity: 1400", "quantity: 800")
        before, head = files(self.drive), self.drive.info().seq
        with self.assertRaises(Stale) as error:
            checked.confirm(self.drive, "undo order-1187")
        self.assertEqual(error.exception.commits, ())
        with redirect_stdout(StringIO()) as text, self.assertRaisesRegex(ValueError, "whole job"):
            review(self.drive, self.order)
        self.assertIn("Needs a person: press/order.txt", text.getvalue())
        self.assertEqual(files(self.drive), before)
        self.assertIn(b"quantity: 800\n", before["press/order.txt"][1])
        self.assertIn("packing.txt", before)
        self.assertEqual(self.drive.info().seq, head)

    def test_wrong_history_identity_or_job(self) -> None:
        head = self.drive.info().seq
        for key in ("drive", "epoch", "id", "job"):
            job = deepcopy(self.order)
            if key == "drive":
                job["drive"] = "other"
            elif key == "epoch":
                job["epoch"] = "previous"
            elif key == "id":
                job["saves"][0]["id"] = self.drive.stat("order.txt").id
            else:
                job["saves"].insert(1, self.shift["saves"][0])
            with self.subTest(key=key), redirect_stdout(StringIO()), self.assertRaises(ValueError):
                review(self.drive, job)
        self.assertEqual(self.drive.info().seq, head)

    def test_unchanged_write_cannot_claim_another_jobs_commit(self) -> None:
        record = Recording(self.agent, "noop")
        head = self.drive.info().seq
        with self.assertRaisesRegex(ValueError, "No new save"):
            record.write(self.moved, self.agent.read_text(self.moved), self.moved)
        with self.assertRaises(ValueError):
            record.finish()
        self.assertEqual(self.drive.info().seq, head)

    def test_extra_folder_and_shared_creation_need_a_person(self) -> None:
        for path in ("new/note.txt", "shared.txt"):
            record = Recording(self.agent, "more")
            record.write(path, "A note.\n")
            job = record.finish()
            if path == "shared.txt":
                self.colleague.write(path, "A note.\n")
            head = self.drive.info().seq
            with self.subTest(path=path), redirect_stdout(StringIO()), self.assertRaises(ValueError):
                review(self.drive, job)
            with self.assertRaises(ValueError):
                record.write("outside.txt", "too late")
            self.assertEqual(self.drive.info().seq, head)

    def test_missing_reply_is_not_retried(self) -> None:
        with redirect_stdout(StringIO()):
            checked = review(self.drive, self.order)
        proxy = self.proxy()
        proxy.fault = lambda method, path: "drop" if path.endswith("/undo") else None
        with self.assertRaises(Unavailable):
            checked.confirm(self.connect(proxy.url), "undo order-1187")
        self.assertEqual(sum(path.endswith("/undo") for _, path in proxy.seen), 1)
        self.assertNotIn("packing.txt", files(self.drive))

    def test_smoke_ignores_inherited_drive_and_requires_confirmation(self) -> None:
        head = self.drive.info().seq
        proxy = self.proxy()
        env = dict(os.environ, BONITO_BIN=binary(), BONITO_URL=proxy.url, BONITO_TOKEN=self.server.token,
                   BONITO_DRIVE=self.name, BONITO_HOME=self.folder(), HOME=self.folder())
        for args, answer, status, expected in (
            ([], "undo order-1187\n", 0, "Preview only"),
            (["--undo"], "", 0, "Cancelled."),
            (["--undo"], "undo order-1187\n", 0, "Verified IDs and contents"),
            (["--undo", "--late-edit"], "undo order-1187\n", 1, "Stale review"),
        ):
            result = subprocess.run([sys.executable, "-B", str(EXAMPLE / "pilot.py"), *args], env=env,
                                    input=answer, text=True, capture_output=True, timeout=60)
            self.assert_private(result.stdout + result.stderr)
            self.assertEqual(result.returncode, status, result.stderr)
            self.assertIn(expected, result.stdout + result.stderr)
            self.assertIn("Keep shift-note", result.stdout)
            self.assertEqual(self.drive.info().seq, head)
            self.assertEqual(proxy.seen, [])
