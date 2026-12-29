"""Accept only the draft changes a person reviewed on a real server."""

from __future__ import annotations

import contextlib
import dataclasses
import io
import os
import textwrap
from typing import Any
from unittest import mock

from support import Case

import bonito_drive as sdk
from bonito_drive import Forbidden, Invalid, NotFound, Stale, Unavailable


class Drafts(Case):
    def draft(self, name: str = "work", *, folder: str = "") -> sdk.Drive:
        self.drive._client.json("POST", self.drive._at + "/drafts", body={"name": name, "folder": folder}, writes=True)
        return self.account.open(self.name + "/" + name)

    def test_review_and_accept_only_the_selected_files(self) -> None:
        first = self.drive.write("café/report", b"original\x00\xff").entry
        other = self.drive.write("café-old/report", b"elsewhere").entry
        keep = self.drive.write("keep", b"unchanged").entry
        draft = self.draft()
        with draft.change("proposals") as change:
            change.write(first, b"draft\x00\xff", exec=True)
            change.write(other, b"later")
        before = self.drive.info().seq
        review = draft.review_draft()
        self.assertIsInstance(review, sdk.DraftReview)
        self.assertEqual((review.id, review.drive, review.base), (draft.id, self.drive.id, before))
        self.assertEqual((review.seq, review.round, review.behind), (draft.info().seq, 0, 0))
        self.assertTrue(review.opening)
        self.assertEqual(len(review.changed), 2)
        selected = next(c for c in review.changed if c.entry.id == first.id)
        self.assertIsInstance(selected, sdk.DraftChange)
        self.assertEqual((selected.kind, selected.was), ("put", first))
        self.assertTrue(selected.entry.exec)
        self.assertEqual(draft.read_bytes(selected.entry), b"draft\x00\xff")
        self.assertEqual(self.drive.read_bytes(first.path), b"original\x00\xff")
        self.assertEqual(self.drive.info().seq, before)

        with mock.patch.object(draft._client, "json", wraps=draft._client.json) as request:
            done = draft.accept_draft(review, ["cafe\u0301", first.path, selected.entry], message="ship report")
        self.assertEqual([c.args[:2] for c in request.call_args_list], [
            ("GET", draft._at + "/review"), ("POST", draft._at + "/accept"),
        ])
        body = request.call_args.kwargs["body"]
        self.assertTrue(body["key"])
        self.assertEqual(body, {"only": [first.id], "key": body["key"], "message": "ship report",
                                "seq": review.seq, "base": review.base, "opening": review.opening})
        self.assertIsInstance(done, sdk.Acceptance)
        self.assertEqual((done.seq, done.accepted, done.left), (before + 1, 1, ()))
        self.assertEqual(next(self.drive.history(first.path)).message, "ship report")
        saved = self.drive.stat(first.path)
        self.assertEqual(saved.id, first.id)
        self.assertTrue(saved.exec)
        self.assertEqual(self.drive.read_bytes(saved), b"draft\x00\xff")
        self.assertEqual(self.drive.read_bytes(first), b"original\x00\xff")
        self.assertEqual(self.drive.stat(other.path), other)
        self.assertEqual(self.drive.read_bytes(other.path), b"elsewhere")
        self.assertEqual(draft.read_bytes(other.path), b"later")
        self.assertEqual(self.drive.stat("keep"), keep)
        self.assertEqual(self.drive.read_bytes("keep"), b"unchanged")
        fresh = draft.review_draft()
        self.assertEqual(fresh.seq, review.seq)
        self.assertGreater(fresh.round, review.round)
        self.assertEqual([c.entry.id for c in fresh.changed], [other.id])
        with self.assertRaises(Stale):
            draft.accept_draft(review, [other.path])
        self.assertEqual(self.drive.info().seq, done.seq)

    def test_reuse_needs_a_new_review_and_then_matches_both_sides_of_move(self) -> None:
        first = self.drive.write("a", b"original").entry
        draft = self.draft()
        token = self.account.create_token("worker", draft.id, write=True)
        with sdk.connect(self.server.url, token.secret, draft.id) as writer:
            seen = writer.write(first, b"reviewed").entry
            writer.write("other", b"not selected")
            review = draft.review_draft()
            unprivileged = writer.review_draft()
            self.assertFalse(unprivileged.opening)
            with self.assertRaises(Forbidden):
                writer.accept_draft(review, ["a"])
            with self.assertRaises(Forbidden):
                draft.accept_draft(unprivileged, ["a"])
            writer.move(seen, "moved")
            replacement = writer.write("a", b"replacement").entry

        with self.assertRaises(Stale):
            draft.accept_draft(review, ["a"])
        self.assertEqual(self.drive.stat("a"), first)
        self.assertEqual(self.drive.read_bytes("a"), b"original")
        self.assertEqual(draft.read_bytes(seen), b"reviewed")
        with self.assertRaises(NotFound):
            self.drive.stat("moved")
        fresh = draft.review_draft()
        with self.assertRaises(Stale):
            draft.accept_draft(fresh, [seen])
        result = draft.accept_draft(fresh, ["a"])
        self.assertEqual((result.accepted, result.left), (2, ()))
        self.assertEqual(self.drive.stat("a").id, replacement.id)
        self.assertEqual(self.drive.read_bytes("a"), b"replacement")
        self.assertEqual(self.drive.stat("moved").id, first.id)
        self.assertEqual(self.drive.read_bytes("moved"), b"reviewed")
        self.assertEqual(draft.read_bytes("other"), b"not selected")
        with self.assertRaises(NotFound):
            self.drive.stat("other")

    def test_folder_scope_and_deleted_tree_are_part_of_the_review(self) -> None:
        self.drive.write("campaign/old/a", b"first")
        self.drive.write("campaign/old/b", b"second")
        original = self.drive.write("campaign/report", b"before").entry
        outside = self.drive.write("elsewhere/report", b"keep").entry
        draft = self.draft(folder="campaign")
        draft.delete("campaign/old")
        draft.write(original, b"after")
        review = draft.review_draft()
        self.assertEqual(review.folder, "campaign")
        deletion, edit = review.changed
        self.assertEqual((deletion.kind, deletion.entry.path, deletion.files), ("delete", "campaign/old", 2))
        with self.assertRaises(Stale):
            draft.accept_draft(dataclasses.replace(review, folder="elsewhere"), [edit.entry])
        with self.assertRaises(Stale):
            hidden = dataclasses.replace(deletion, files=0)
            draft.accept_draft(dataclasses.replace(review, changed=(hidden, edit)), [deletion.entry])
        self.assertEqual(draft.accept_draft(review, ["campaign/report"]).accepted, 1)
        self.assertEqual(self.drive.read_bytes(original.path), b"after")
        self.assertEqual(self.drive.read_bytes("campaign/old/a"), b"first")
        self.assertEqual(self.drive.read_bytes("campaign/old/b"), b"second")
        self.assertEqual(self.drive.stat(outside.path), outside)
        self.assertEqual(self.drive.read_bytes(outside.path), b"keep")

    def test_empty_unmatched_and_altered_choices_cannot_expand_the_selection(self) -> None:
        draft = self.draft()
        draft.write("a", b"one")
        draft.write("b", b"two")
        review = draft.review_draft()
        a, b = review.changed
        bad: tuple[Any, ...] = ([], (), None, "a", b"a", [""], ["a", " "], [a.entry.id, None])
        with mock.patch.object(draft._client, "json", wraps=draft._client.json) as request:
            for paths in bad:
                with self.subTest(paths=paths), self.assertRaises(Invalid):
                    draft.accept_draft(review, paths)
            with self.assertRaises(NotFound):
                draft.accept_draft(review, ["a", "missing"])
            for wrong in (dataclasses.replace(a.entry, id=b.entry.id), dataclasses.replace(a.entry, path="b"),
                          dataclasses.replace(a.entry, rev=a.entry.rev + 1)):
                with self.assertRaises(Stale):
                    draft.accept_draft(review, ["b", wrong])
            for mismatch in (
                dataclasses.replace(review, opening="different"), dataclasses.replace(review, seq=review.seq + 1),
                dataclasses.replace(review, round=1), dataclasses.replace(review, base=1),
                dataclasses.replace(review, changed=(a,)), dataclasses.replace(review, changed=(b, a)),
                dataclasses.replace(review, changed=(dataclasses.replace(a, entry=b.entry), b)),
            ):
                with self.assertRaises(Stale):
                    draft.accept_draft(mismatch, ["a"])
            self.assertTrue(all(c.args[0] == "GET" for c in request.call_args_list))
        self.assertEqual(self.drive.info().seq, 0)
        self.assertEqual(draft.review_draft(), review)
        result = draft.accept_draft(review, [a.entry])
        self.assertEqual(result.accepted, 1)
        self.assertEqual(self.drive.read_bytes("a"), b"one")
        self.assertEqual([c.entry for c in draft.review_draft().changed], [b.entry])

    def test_reopen_and_another_draft_with_the_same_name(self) -> None:
        draft = self.draft()
        draft.write("a", b"one")
        review = draft.review_draft()
        draft._client.json("POST", draft._at + "/drop", writes=True)
        draft._client.json("POST", draft._at + "/reopen", writes=True)
        reopened = draft.review_draft()
        self.assertEqual((reopened.seq, reopened.base, reopened.changed), (review.seq, review.base, review.changed))
        self.assertNotEqual(reopened.opening, review.opening)
        with self.assertRaises(Stale):
            draft.accept_draft(review, ["a"])
        draft._client.json("POST", draft._at + "/drop", writes=True)
        other = self.draft()
        other.write("a", b"two")
        self.assertNotEqual(other.id, review.id)
        with mock.patch.object(other._client, "json") as request:
            with self.assertRaises(Invalid):
                other.accept_draft(review, ["a"])
            with self.assertRaises(Invalid):
                other.accept_draft(dataclasses.replace(review, id=other.id, drive="another"), ["a"])
            with self.assertRaises(Invalid):
                self.drive.accept_draft(review, ["a"])
            request.assert_not_called()
        self.assertEqual(self.drive.info().seq, 0)
        self.assertEqual(other.read_bytes("a"), b"two")

    def test_moved_folder_changes_the_path_but_not_the_file_revision(self) -> None:
        base = self.drive.write("live/a", b"base").entry
        neighbor = self.drive.write("live/b", b"neighbor").entry
        draft = self.draft()
        seen = draft.write(base, b"reviewed").entry
        draft.write(neighbor, b"not selected")
        review = draft.review_draft()
        folder = draft.move("live", "archive").entry
        moved = draft.stat("archive/a")
        self.assertEqual((seen.id, seen.rev), (moved.id, moved.rev))
        draft.write("live/a", b"replacement")
        with self.assertRaises(Stale):
            draft.accept_draft(review, ["live/a"])
        fresh = draft.review_draft()
        with self.assertRaises(Stale):
            draft.accept_draft(fresh, [seen])
        with self.assertRaises(Invalid):
            draft.accept_draft(fresh, ["archive/a"])
        self.assertEqual(self.drive.stat("live/a"), base)
        self.assertEqual(self.drive.read_bytes("live/a"), b"base")
        with self.assertRaises(NotFound):
            self.drive.stat("archive")
        self.assertEqual(draft.accept_draft(fresh, [folder, moved]).accepted, 2)
        self.assertEqual(self.drive.stat("archive/a").id, base.id)
        self.assertEqual(self.drive.read_bytes("archive/a"), b"reviewed")
        self.assertEqual(self.drive.read_bytes("archive/b"), b"neighbor")
        self.assertEqual(draft.read_bytes("archive/b"), b"not selected")
        self.assertEqual(draft.read_bytes("live/a"), b"replacement")
        with self.assertRaises(NotFound):
            self.drive.stat("live/a")

    def test_an_edit_cannot_land_at_the_old_path_when_another_move_blocks_its_folder(self) -> None:
        first = self.drive.write("live/a", b"original").entry
        self.drive.write("archive/old", b"earlier")
        self.drive.write("prior/old", b"earliest")
        draft = self.draft()
        draft.write(first, b"proposal")
        draft.move("prior", "oldest")
        draft.move("archive", "prior")
        draft.move("live", "archive")
        review = draft.review_draft()
        # "archive" includes the first two moves at that path but omits the
        # move that frees "prior". The server alone would edit live/a.
        with self.assertRaises(Invalid):
            draft.accept_draft(review, ["archive"])
        self.assertEqual(self.drive.read_bytes("live/a"), b"original")
        self.assertEqual(self.drive.read_bytes("archive/old"), b"earlier")
        self.assertEqual(self.drive.read_bytes("prior/old"), b"earliest")
        done = draft.accept_draft(review, ["archive", "prior"])
        self.assertEqual((done.accepted, done.left), (4, ()))
        self.assertEqual(self.drive.read_bytes("archive/a"), b"proposal")
        self.assertEqual(self.drive.read_bytes("prior/old"), b"earlier")
        self.assertEqual(self.drive.read_bytes("oldest/old"), b"earliest")

    def test_subfolder_moved_back_below_a_reused_name(self) -> None:
        first = self.drive.write("team/reports/a", b"original").entry
        draft = self.draft()
        edit = draft.write(first, b"proposal").entry
        archive = draft.move("team", "archive").entry
        draft.mkdir("team")
        reports = draft.move("archive/reports", "team/reports").entry
        review = draft.review_draft()
        # The edit has the same path and parent as before. Omitting the
        # second move would accept it at archive/reports/a instead.
        with self.assertRaises(Invalid):
            draft.accept_draft(review, [archive, edit])
        self.assertEqual(self.drive.info().seq, first.rev)
        self.assertEqual(self.drive.read_bytes("team/reports/a"), b"original")
        done = draft.accept_draft(review, [archive, reports, edit])
        self.assertEqual((done.accepted, done.left), (4, ()))
        self.assertEqual(self.drive.read_bytes("team/reports/a"), b"proposal")
        with self.assertRaises(NotFound):
            self.drive.stat("archive/reports/a")

    def test_folder_move_must_free_a_case_equivalent_name(self) -> None:
        first = self.drive.write("live/a", b"original").entry
        existing = self.drive.write("ΜΑΪ\u0301ΟΥ/old", b"keep").entry
        draft = self.draft()
        draft.write(first, b"proposal")
        prior = draft.move("ΜΑΪ\u0301ΟΥ", "prior").entry
        draft.move("live", "Μαΐου")
        review = draft.review_draft()
        with self.assertRaises(Invalid):
            draft.accept_draft(review, ["Μαΐου"])
        self.assertEqual(self.drive.info().seq, existing.rev)
        self.assertEqual(self.drive.read_bytes("live/a"), b"original")
        done = draft.accept_draft(review, ["Μαΐου", prior])
        self.assertEqual((done.accepted, done.left), (3, ()))
        self.assertEqual(self.drive.read_bytes("Μαΐου/a"), b"proposal")
        self.assertEqual(self.drive.read_bytes("prior/old"), b"keep")

    def test_replacing_a_folder_depends_on_moving_its_kept_files_out(self) -> None:
        first = self.drive.write("live/a", b"original").entry
        keep = self.drive.write("archive/save", b"keep").entry
        draft = self.draft()
        draft.write(first, b"proposal")
        draft.move("archive/save", "rescued")
        draft.delete("archive")
        draft.move("live", "archive")
        review = draft.review_draft()
        with self.assertRaises(Invalid):
            draft.accept_draft(review, [c.entry for c in review.changed if c.entry.path != "rescued"])
        self.assertEqual(self.drive.read_bytes("live/a"), b"original")
        self.assertEqual(self.drive.stat("archive/save"), keep)
        result = draft.accept_draft(review, ["archive"])
        self.assertEqual((result.accepted, result.left), (4, ()))
        self.assertEqual(self.drive.read_bytes("archive/a"), b"proposal")
        self.assertEqual(self.drive.stat("rescued").id, keep.id)
        self.assertEqual(self.drive.read_bytes("rescued"), b"keep")

    def test_a_conflict_can_block_a_required_folder_move_even_if_selected(self) -> None:
        first = self.drive.write("live/a", b"original").entry
        target = self.drive.write("archive", b"before").entry
        draft = self.draft()
        draft.write(first, b"proposal")
        draft.write(target, b"draft edit")
        draft.move("archive", "previous")
        draft.move("live", "archive")
        self.drive.write(target, b"drive edit")
        draft._client.json("POST", draft._at + "/update", writes=True)
        review = draft.review_draft()
        with self.assertRaisesRegex(Invalid, "conflict"):
            draft.accept_draft(review, ["archive"])
        self.assertEqual(self.drive.read_bytes("live/a"), b"original")
        self.assertEqual(self.drive.read_bytes("archive"), b"drive edit")
        self.assertEqual(draft.read_bytes("archive/a"), b"proposal")

    def test_parent_advance_requires_an_explicit_update_and_new_review(self) -> None:
        base = self.drive.write("a", b"base").entry
        draft = self.draft()
        draft.write(base, b"proposal")
        review = draft.review_draft()
        keep = self.drive.write("keep", b"new parent commit").entry
        behind = draft.review_draft()
        self.assertEqual(behind.behind, 1)
        with mock.patch.object(draft._client, "json", wraps=draft._client.json) as request:
            for old in (review, behind):
                with self.assertRaises(Stale):
                    draft.accept_draft(old, ["a"])
            self.assertTrue(all(c.args[0] == "GET" for c in request.call_args_list))
        self.assertEqual(draft.review_draft(), behind)
        self.assertEqual(self.drive.read_bytes("a"), b"base")
        draft._client.json("POST", draft._at + "/update", writes=True)
        with self.assertRaises(Stale):
            draft.accept_draft(review, ["a"])
        fresh = draft.review_draft()
        self.assertEqual((fresh.behind, fresh.base), (0, keep.rev))
        self.assertEqual(draft.accept_draft(fresh, ["a"]).accepted, 1)
        self.assertEqual(self.drive.read_bytes("a"), b"proposal")
        self.assertEqual(self.drive.stat("keep"), keep)
        self.assertEqual(self.drive.read_bytes("keep"), b"new parent commit")

    def test_partial_result_keeps_the_commit_conflict_and_original_versions(self) -> None:
        base = self.drive.write("a", b"original\n").entry
        draft = self.draft()
        changed = draft.write(base, b"proposal\n").entry
        clean = draft.write("clean", b"clean\x00\n").entry
        draft.write("other", b"unselected")
        parent = self.drive.write(base, b"parent\n").entry
        draft._client.json("POST", draft._at + "/update", writes=True)
        review = draft.review_draft()
        conflict = next(c for c in review.changed if c.entry.id == base.id)
        self.assertEqual(conflict.was, parent)
        assert conflict.conflict is not None
        self.assertEqual(draft.read_bytes(conflict.conflict), b"parent\n")
        result = draft.accept_draft(review, ["a", "clean"])
        self.assertEqual((result.accepted, result.seq), (1, parent.rev + 1))
        left, = result.left
        self.assertTrue(left.reason)
        self.assertEqual((left.entry, left.was, left.conflict), (conflict.entry, parent, conflict.conflict))
        self.assertEqual(self.drive.stat("clean").id, clean.id)
        self.assertEqual(self.drive.read_bytes("clean"), b"clean\x00\n")
        with self.assertRaises(NotFound):
            self.drive.stat("other")
        self.assertEqual(self.drive.stat("a"), parent)
        self.assertEqual(self.drive.read_bytes("a"), b"parent\n")
        self.assertEqual(self.drive.read_bytes(base), b"original\n")
        self.assertEqual(draft.read_bytes("a"), b"proposal\n")
        self.assertEqual(draft.read_bytes(changed), b"proposal\n")
        refused = draft.accept_draft(draft.review_draft(), ["a"])
        self.assertEqual((refused.accepted, refused.seq, refused.left), (0, 0, result.left))
        self.assertEqual(self.drive.info().seq, result.seq)

    def test_writer_changes_selected_entry_during_accept(self) -> None:
        base = self.drive.write("a", b"original").entry
        draft = self.draft()
        seen = draft.write(base, b"reviewed").entry
        draft.write("b", b"later")
        proxy = self.proxy()
        with sdk.connect(proxy.url, self.server.token, draft.id) as reviewer:
            review = reviewer.review_draft()
            proxy.seen.clear()

            def race(method: str, path: str) -> None:
                if method == "POST" and path.endswith("/accept"):
                    draft.write(seen, b"changed during accept")

            proxy.fault = race
            with self.assertRaises(Stale):
                reviewer.accept_draft(review, [seen])
        self.assertEqual(proxy.seen, [("GET", draft._at + "/review"), ("POST", draft._at + "/accept")])
        self.assertEqual(self.drive.stat("a"), base)
        self.assertEqual(self.drive.read_bytes("a"), b"original")
        self.assertEqual(draft.read_bytes("a"), b"changed during accept")
        self.assertEqual(draft.read_bytes(seen), b"reviewed")
        with self.assertRaises(NotFound):
            self.drive.stat("b")

    def test_uncertain_reply_does_not_replay_an_accept(self) -> None:
        draft = self.draft()
        proxy = self.proxy()
        with sdk.connect(proxy.url, self.server.token, draft.id, patience=5) as reviewer:
            for failure in ("drop", "503", "damage"):
                with self.subTest(failure=failure):
                    entry = draft.write(failure, b"\x00exact").entry
                    review = reviewer.review_draft()
                    before = self.drive.info().seq
                    proxy.seen.clear()
                    proxy.fault = lambda method, path: failure if path.endswith("/accept") else None
                    with self.assertRaisesRegex(Unavailable, "history"):
                        reviewer.accept_draft(review, [entry])
                    self.assertEqual(proxy.seen, [("GET", draft._at + "/review"), ("POST", draft._at + "/accept")])
                    self.assertEqual(self.drive.info().seq, before + 1)
                    self.assertEqual(self.drive.stat(failure).id, entry.id)
                    self.assertEqual(self.drive.read_bytes(failure), b"\x00exact")

    def test_incomplete_success_reply_is_not_a_confirmation(self) -> None:
        draft = self.draft()
        send = draft._client.json
        for bad in ({"accepted": 1, "left": []}, {"accepted": True, "seq": 2, "left": []},
                    {"accepted": 1, "seq": 3, "left": {}}, {"accepted": 0, "left": []}):
            entry = draft.write(f"file-{self.drive.info().seq}", b"saved").entry
            review = draft.review_draft()
            before = self.drive.info().seq

            def damaged(*args: Any, **kwargs: Any) -> Any:
                data = send(*args, **kwargs)
                return bad if args[1].endswith("/accept") else data

            with self.subTest(reply=bad), mock.patch.object(draft._client, "json", side_effect=damaged) as request:
                with self.assertRaisesRegex(Unavailable, "history"):
                    draft.accept_draft(review, [entry])
                self.assertEqual([call.args[0] for call in request.call_args_list], ["GET", "POST"])
            self.assertEqual(self.drive.info().seq, before + 1)
            self.assertEqual(self.drive.read_bytes(entry.path), b"saved")

    def test_docstring_example_runs_with_and_without_confirmation(self) -> None:
        base = self.drive.write("proofs/report", b"before").entry
        draft = self.draft()
        draft.write(base, b"after")
        draft.write("other", b"wait")
        assert sdk.Drive.accept_draft.__doc__ is not None
        code = textwrap.dedent(sdk.Drive.accept_draft.__doc__.split("::\n", 1)[1])
        env = {"BONITO_URL": self.server.url, "BONITO_TOKEN": self.server.token, "BONITO_DRIVE": self.name + "/work"}
        with mock.patch.dict(os.environ, env), contextlib.redirect_stdout(io.StringIO()) as out:
            with mock.patch("builtins.input", return_value=""):
                exec(code, {})
            self.assertIn("proofs/report", out.getvalue())
            self.assertEqual(self.drive.read_bytes(base.path), b"before")
            with mock.patch("builtins.input", return_value="y"):
                exec(code, {})
        self.assertIn("Saved 1 in commit", out.getvalue())
        self.assertEqual(self.drive.read_bytes(base.path), b"after")
        with self.assertRaises(NotFound):
            self.drive.stat("other")
