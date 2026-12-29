"""Entry writes survive renames without losing path guards or earlier commit answers."""

from __future__ import annotations

import unittest
from dataclasses import replace
from typing import Any
from unittest.mock import patch

from support import Case

from bonito_drive import Committed, Entry, KeyReused, OnConflict, Stale, Unavailable
from bonito_drive._types import parse


class RenamedEntry(Case):
    def test_merge_after_move(self) -> None:
        seen = self.drive.write("draft.md", "one\n").entry
        change = self.drive.change(key="rewrite")
        change.write(seen, "two\n", on_conflict="merge")
        moved = self.drive.move(seen, "final/draft.md").entry
        other = self.drive.write("draft.md", "other\n").entry
        saved = change.commit().results[0]
        self.assertEqual((saved.entry.id, saved.entry.path), (seen.id, moved.path))
        self.assertEqual(self.drive.read_text(moved.path), "two\n")
        self.assertEqual(self.drive.stat(other.path), other)
        events = list(self.drive.history(id=seen.id))
        self.assertEqual([e.kind for e in events], ["put", "move", "put"])
        self.assertEqual(events[1].from_path, seen.path)
        retry = self.drive.change(key="rewrite")
        retry.write(seen, "two\n", on_conflict="merge")
        self.assertEqual(retry.commit(), change.result)
        self.assertEqual(self.drive.info().seq, saved.entry.rev)

    def test_another_operation_still_needs_the_original_path(self) -> None:
        with self.drive.change() as create:
            create.write("live/a", "mine")
            create.write("next/a", "theirs")
        seen = self.drive.stat("live/a")
        other = self.drive.stat("next/a")
        self.assertEqual(seen.rev, other.rev)
        changes = []
        modes: tuple[OnConflict, ...] = ("merge", "copy")
        for mode in modes:
            for base in (None, seen.rev):
                move = self.drive.change()
                move.write(seen, "update", on_conflict=mode)
                move.move(seen.path, "out", base=base)
                delete = self.drive.change()
                delete.write(seen, "update", on_conflict=mode)
                delete.delete(seen.path, base=base)
                changes.extend([(mode, base, "move", move), (mode, base, "delete", delete)])
        with self.drive.change() as swap:
            swap.move("live", "old")
            swap.move("next", "live")
        seq = self.drive.info().seq
        for mode, base, action, change in changes:
            with self.subTest(mode=mode, base=base, action=action), self.assertRaises(Stale):
                change.commit()
        self.assertEqual(self.drive.info().seq, seq)
        self.assertEqual(self.drive.stat("live/a").id, other.id)
        self.assertEqual(self.drive.read_text("live/a"), "theirs")
        self.assertEqual(self.drive.read_text("old/a"), "mine")

    def test_parent_swap_keeps_the_revision_but_changes_the_file_at_the_path(self) -> None:
        with self.drive.change() as create:
            create.write("live/a", "mine", exec=True)
            create.write("next/a", "theirs")
        seen = self.drive.stat("live/a")
        with self.drive.change() as swap:
            swap.move("live", "old")
            swap.move("next", "live")
        other = self.drive.stat("live/a")
        self.assertEqual(seen.rev, other.rev)
        self.assertNotEqual(seen.id, other.id)
        saved = self.drive.write(seen, "update", on_conflict="merge")
        self.assertEqual((saved.entry.id, saved.entry.path, saved.entry.exec), (seen.id, "old/a", True))
        self.assertEqual(self.drive.read_text("old/a"), "update")
        self.assertEqual(self.drive.stat("live/a"), other)

    def test_copy_beside_the_moved_file(self) -> None:
        seen = self.drive.write("draft.md", "one\n").entry
        moved = self.drive.move(seen, "final/draft.md").entry
        theirs = self.drive.write(moved, "theirs\n").entry
        other = self.drive.write(seen.path, "other\n").entry
        saved = self.drive.write(seen, "mine\n", on_conflict="copy")
        self.assertEqual((saved.outcome, saved.entry), ("copied", theirs))
        assert saved.copy is not None
        self.assertEqual((saved.copy.parent, saved.copy.copy_of), (theirs.parent, seen.id))
        self.assertEqual(self.drive.read_text(saved.copy), "mine\n")
        self.assertEqual(self.drive.stat(moved.path), theirs)
        self.assertEqual(self.drive.stat(other.path), other)

    def test_default_still_refuses_a_parent_move(self) -> None:
        seen = self.drive.write("notes/draft.md", "one\n").entry
        self.drive.move("notes", "final")
        moved = self.drive.stat("final/draft.md")
        self.assertEqual(moved.rev, seen.rev)
        with self.assertRaises(Stale):
            self.drive.write(seen, "two\n")
        self.assertEqual(self.drive.stat(moved.path), moved)


class EntryRetries(Case):
    def test_stale_must_identify_the_moved_file(self) -> None:
        seen = self.drive.write("draft", "one").entry
        moved = replace(seen, path="final")
        for current in (None, seen, replace(seen, path=""), replace(moved, id="other"), replace(moved, deleted=True)):
            with self.subTest(current=current):
                change = self.drive.change()
                change.write(seen, "two", on_conflict="copy")
                refusal = Stale("Cannot confirm the move.", current=current)
                with patch.object(self.drive._client, "json", side_effect=refusal) as send:
                    with self.assertRaises(Stale) as failed:
                        change.commit()
                self.assertIs(failed.exception, refusal)
                self.assertEqual(send.call_count, 1)

    def test_replacement_during_copy_is_reported(self) -> None:
        seen = self.drive.write("draft", "one").entry
        moved = self.drive.move(seen, "final").entry
        other = self.connect()
        send = self.drive._client.json

        def replace_after_refusal(*args: Any, **kwargs: Any) -> Any:
            try:
                return send(*args, **kwargs)
            except Stale:
                other.delete(moved)
                other.write(moved.path, "replacement")
                raise

        change = self.drive.change(key="rewrite")
        change.write(seen, "mine", on_conflict="copy")
        with patch.object(self.drive._client, "json", side_effect=replace_after_refusal):
            with self.assertRaisesRegex(Unavailable, "may be saved"):
                change.commit()
        self.assertIsNone(change.result)
        seq = self.drive.info().seq
        with self.assertRaisesRegex(Unavailable, "may be saved"):
            change.commit()
        self.assertEqual(self.drive.info().seq, seq)
        self.assertEqual(self.drive.read_text("final"), "replacement")
        copy, = (e for e in self.drive.list() if e.copy_of)
        self.assertEqual(copy.copy_of, self.drive.stat("final").id)
        self.assertEqual(self.drive.read_text(copy), "mine")

    def original_commit(self, key: str, seen: Entry, mode: OnConflict, multi: bool) -> Committed:
        # Freeze the old SDK's request independently of Change.write and Change.commit.
        ops = [{
            "kind": "put", "path": seen.path, "base": seen.rev, "exec": seen.exec,
            "on_conflict": mode, "id": seen.id, "content": {"size": 3, "inline": "dHdv"},
        }]
        if multi:
            ops.append({
                "kind": "put", "path": key + "-extra", "base": 0, "exec": False,
                "on_conflict": "refuse", "content": {"size": 5, "inline": "dGhyZWU="},
            })
        body = {"key": key, "message": "", "ops": ops}
        reply = self.drive._client.json("POST", self.drive._at + "/commits", body=body, repeatable=True, writes=True)
        return parse(Committed, reply)

    def test_rebuild_an_original_sdk_commit(self) -> None:
        modes: tuple[OnConflict, ...] = ("merge", "copy", "refuse")
        for mode in modes:
            for multi in (False, True):
                with self.subTest(mode=mode, multi=multi):
                    key = f"{mode}-{multi}"
                    seen = self.drive.write(key, "one").entry
                    first = self.original_commit(key, seen, mode, multi)
                    retry = self.drive.change(key=key)
                    retry.write(seen, "two", on_conflict=mode)
                    if multi:
                        retry.write(key + "-extra", "three")
                    self.assertEqual(retry.commit(), first)
                    self.assertEqual(self.drive.info().seq, first.seq)

    def test_original_answer_survives_path_reuse_but_not_changed_content(self) -> None:
        seen = self.drive.write("draft", "one", exec=True).entry
        first = self.original_commit("rewrite", seen, "merge", False)
        self.drive.move("draft", "final")
        other = self.drive.write("draft", "other").entry
        seq = self.drive.info().seq
        wrong = self.drive.change(key="rewrite")
        wrong.write(seen, "different", on_conflict="merge")
        with self.assertRaises(KeyReused):
            wrong.commit()
        retry = self.drive.change(key="rewrite")
        retry.write(seen, "two", on_conflict="merge")
        self.assertEqual(retry.commit(), first)
        self.assertEqual(self.drive.info().seq, seq)
        self.assertEqual(self.drive.stat("draft"), other)
        self.assertEqual(self.drive.read_text("final"), "two")

    def test_replay_a_copy_after_another_move(self) -> None:
        seen = self.drive.write("draft", "one").entry
        moved = self.drive.move(seen, "next/draft").entry
        self.drive.write(moved, "theirs")
        change = self.drive.change("keep both", key="copy")
        change.write(seen, "mine", on_conflict="copy")
        first = change.commit()
        self.assertEqual(first.results[0].outcome, "copied")
        self.drive.move("next", "final")
        seq = self.drive.info().seq
        wrong = self.drive.change("different", key="copy")
        wrong.write(seen, "mine", on_conflict="copy")
        with self.assertRaises(KeyReused):
            wrong.commit()
        retry = self.drive.change("keep both", key="copy")
        retry.write(seen, "mine", on_conflict="copy")
        self.assertEqual(retry.commit(), first)
        self.assertEqual(self.drive.info().seq, seq)
        self.assertEqual(sorted(self.drive.read_text(e) for e in self.drive.list("final")), ["mine", "theirs"])

    def test_replay_after_a_lost_reply_and_move(self) -> None:
        seen = self.drive.write("draft", "one").entry
        proxy = self.proxy()
        drive = self.connect(proxy.url, patience=0)
        change = drive.change(key="rewrite")
        change.write(seen, "two", on_conflict="merge")
        proxy.fault = lambda m, p: "drop" if p.endswith("/commits") else None
        with self.assertRaises(Unavailable):
            change.commit()
        self.assertIsNone(change.result)
        saved = self.drive.stat("draft")
        self.assertEqual(self.drive.read_text(saved), "two")
        self.drive.move(saved, "final")
        seq = self.drive.info().seq
        proxy.fault = lambda m, p: None
        answer = change.commit()
        self.assertEqual((answer.seq, answer.results[0].entry), (saved.rev, saved))
        self.assertEqual(self.drive.info().seq, seq)


if __name__ == "__main__":
    unittest.main()
