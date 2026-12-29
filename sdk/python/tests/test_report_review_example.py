"""Exercise the report review example against a real local server."""

from __future__ import annotations

import json
import os
from pathlib import Path
import subprocess
import sys

from support import Case, binary
from bonito_drive import Account, Entry, ReadRef, Stale, Unavailable, connect_account

EXAMPLE = Path(__file__).resolve().parents[1] / "examples" / "report_review"
sys.path.insert(0, str(EXAMPLE))
from review import REPORT, REVIEW, TALLY, flag, reply

QUOTE = "We shipped 481 orders."
DRAFT = f"# This week\n\n{QUOTE}\nReturns stayed flat.\n"


class ReportReview(Case):
    def writer(self, label: str, url: str = "", *, patience: float = 10) -> Account:
        token = self.account.create_token(label, self.name, write=True)
        account = connect_account(url or self.server.url, token.secret, session=label, patience=patience)
        self.addCleanup(account.close)
        return account

    def setUp(self) -> None:
        super().setUp()
        self.editor = self.writer("editor")
        self.analyst = self.writer("analyst")
        drive = self.analyst.open(self.name)
        self.tally = drive.write(TALLY, "418\n").entry
        self.report = drive.write(REPORT, DRAFT).entry

    def flag(self) -> Entry:
        return flag(self.editor, self.name, self.report, QUOTE)

    def refused(self, review: Entry, reason: str) -> None:
        before = self.drive.info().seq
        with self.assertRaisesRegex(ValueError, reason):
            reply(self.analyst, self.name, review)
        self.assertEqual(self.drive.info().seq, before)

    def test_reply_preserves_quote_authors_and_source(self) -> None:
        review = self.flag()
        original = json.loads(self.drive.read_text(review))
        self.assertEqual((original["report_id"], original["report_rev"]), (self.report.id, self.report.rev))
        self.assertEqual(original["report_author"], "analyst")
        self.assertEqual((original["reviewer"], original["quote"]), ("editor", QUOTE))
        self.assertEqual(self.drive.stat(REPORT), self.report)

        updated = reply(self.analyst, self.name, review)
        answered = self.drive.stat(REVIEW)
        self.assertEqual((updated.id, updated.rev), (self.report.id, answered.rev))
        line = f"We shipped 418 orders. [Dispatch tally](shipped.txt) (revision {self.tally.rev})"
        self.assertEqual(self.drive.read_text(updated), DRAFT.replace(QUOTE, line))
        self.assertEqual(self.drive.read_text(self.report), DRAFT)
        note = json.loads(self.drive.read_text(answered))
        response = note.pop("reply")
        self.assertEqual(note, original)
        self.assertEqual(response["by"], "analyst")
        self.assertIn(line, response["text"])
        self.assertEqual([e.entry.actor.label for e in self.drive.history(REVIEW)], ["analyst", "editor"])
        origin = self.drive.inputs(updated)
        self.assertFalse(origin.incomplete or origin.changed)
        assert origin.commit is not None
        self.assertEqual(origin.commit.reads, (ReadRef(self.tally.id, self.tally.rev),))
        self.refused(review, "reply")
        self.refused(answered, "already has a reply")
        self.drive.write(self.tally, "422\n")
        self.assertTrue(self.drive.inputs(updated).changed)

    def test_missing_partial_and_ambiguous_quotes(self) -> None:
        report = self.drive.write(self.report, DRAFT + QUOTE + "\n").entry
        before = self.drive.info().seq
        for quote in ("", "481", "Returns stayed flat.", "We shipped 418 orders.", QUOTE):
            with self.subTest(quote=quote):
                with self.assertRaisesRegex(ValueError, "exactly once"):
                    flag(self.editor, self.name, report, quote)
                self.assertEqual(self.drive.info().seq, before)

    def test_changed_quote_and_later_revision_with_identical_text(self) -> None:
        review = self.flag()
        newer = self.drive.write(self.report, DRAFT.replace("481", "482")).entry
        self.refused(review, "new review")
        self.drive.write(newer, DRAFT)
        self.refused(review, "new review")

    def test_identical_replacement_at_the_old_name(self) -> None:
        review = self.flag()
        self.drive.move(self.report, "archive.md")
        replacement = self.drive.write(REPORT, DRAFT).entry
        self.assertNotEqual(replacement.id, self.report.id)
        self.refused(review, "new review")

    def test_same_writer_and_changed_tally_are_refused(self) -> None:
        review = self.flag()
        with self.assertRaisesRegex(ValueError, "distinct labels"):
            reply(self.editor, self.name, review)
        self.drive.write(self.tally, "422\n")
        self.refused(review, "new review")

    def test_edited_review_must_match_history_and_tally(self) -> None:
        review = self.flag()
        original = json.loads(self.drive.read_text(review))
        for field, value, reason in (
            ("report_author", "someone else", "history"),
            ("report_rev", float(self.report.rev), "history"),
            ("proposed", "We shipped 999 orders.", "does not support"),
        ):
            with self.subTest(field=field):
                with self.editor.open(self.name).change() as change:
                    change.record_reads(self.report, self.tally)
                    change.write(review, json.dumps({**original, field: value}))
                self.refused(review, "review changed")
                review = self.drive.stat(REVIEW)
                self.refused(review, reason)

    def test_changed_review_during_commit_leaves_report_alone(self) -> None:
        review = self.flag()
        proxy = self.proxy()

        def edit_first(method: str, path: str) -> None:
            if method == "POST" and path.endswith("/commits"):
                self.drive.write(review, "Please wait.\n")

        proxy.fault = edit_first
        with self.assertRaises(Stale):
            reply(self.writer("backup", proxy.url), self.name, review)
        self.assertEqual(self.drive.stat(REPORT), self.report)
        self.assertEqual(self.drive.read_text(REVIEW), "Please wait.\n")

    def test_identical_racing_reply_is_reported(self) -> None:
        review = self.flag()
        proxy = self.proxy()

        def answer_first(method: str, path: str) -> None:
            if method == "POST" and path.endswith("/commits"):
                reply(self.analyst, self.name, review)

        proxy.fault = answer_first
        with self.assertRaisesRegex(ValueError, "identical save"):
            reply(self.writer("analyst", proxy.url), self.name, review)
        self.assertEqual(len(list(self.drive.history(REVIEW))), 2)
        self.assertEqual(len(list(self.drive.history(REPORT))), 2)

    def test_lost_response_leaves_one_correction_and_one_reply(self) -> None:
        review = self.flag()
        before = self.drive.info().seq
        proxy = self.proxy()
        worker = self.writer("backup", proxy.url, patience=0)
        proxy.fault = lambda method, path: "drop" if path.endswith("/commits") else None
        with self.assertRaises(Unavailable):
            reply(worker, self.name, review)
        self.assertEqual(sum(path.endswith("/commits") for _, path in proxy.seen), 1)
        answered = self.drive.stat(REVIEW)
        corrected = self.drive.stat(REPORT)
        self.assertEqual((corrected.rev, answered.rev), (before + 1, before + 1))
        self.assertIn("We shipped 418 orders.", self.drive.read_text(corrected))
        self.assertEqual(json.loads(self.drive.read_text(answered))["reply"]["by"], "backup")
        self.refused(review, "review changed")
        self.refused(answered, "already has a reply")
        self.assertEqual(self.drive.info().seq, before + 1)

    def test_smoke_ignores_existing_connection(self) -> None:
        before = self.drive.info().seq
        env = dict(os.environ, BONITO_BIN=binary(), BONITO_URL=self.server.url,
                   BONITO_DRIVE=self.name, BONITO_TOKEN=self.server.token)
        run = subprocess.run([sys.executable, "-B", str(EXAMPLE / "run_review.py")],
                             env=env, text=True, capture_output=True, timeout=60)
        if self.server.token in run.stdout + run.stderr:
            self.fail("The example printed a credential.")
        self.assertEqual(run.returncode, 0, run.stderr)
        self.assertIn(QUOTE, run.stdout)
        self.assertIn("We shipped 418 orders.", run.stdout)
        self.assertIn("Recorded source shipped.txt revision 1 current", run.stdout)
        self.assertEqual(self.drive.info().seq, before)
