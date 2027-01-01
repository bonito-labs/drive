"""Equivalent Unicode path spellings in draft reviews and trash listings."""

from __future__ import annotations

from contextlib import AbstractContextManager
from typing import Any
from unittest.mock import patch

from support import Case

from bonito_drive import NotFound

NFC = "caf\u00e9"
NFD = "cafe\u0301"


class UnicodePaths(Case):
    def test_accept_draft_by_equivalent_folder_name(self) -> None:
        self.drive._client.json("POST", self.drive._at + "/drafts", body={"name": "work"}, writes=True)
        draft = self.account.open(self.name + "/work")
        note = draft.write(NFC + "/note", "draft").entry
        draft.write("other", "unselected")
        draft.accept_draft(draft.review_draft(), [NFD])
        self.assertEqual(self.drive.stat(note.path).id, note.id)
        with self.assertRaises(NotFound):
            self.drive.stat("other")

    def older_server(self) -> AbstractContextManager[Any]:
        get = self.drive._get

        def older(what: str, query: dict[str, Any] | None = None) -> Any:
            return get(what, {k: v for k, v in (query or {}).items() if k != "gone"})

        return patch.object(self.drive, "_get", older)

    def test_restore_from_older_server_trash(self) -> None:
        original = self.drive.write(NFC, "draft").entry
        self.drive.delete(NFC)
        with self.older_server():
            self.drive.restore(NFD)
        self.assertEqual(self.drive.stat(NFC).id, original.id)

    def test_older_server_recognizes_deleted_ancestor(self) -> None:
        self.drive.write(NFC + "/note", "draft")
        self.drive.delete(NFC)
        with self.older_server():
            with self.assertRaisesRegex(NotFound, "too old to tell"):
                self.drive.restore(NFD + "/note")
