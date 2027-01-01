"""Equivalent Unicode spellings name the same file within a change."""

from support import Case

from bonito_drive import Invalid

NFC = "caf\u00e9"
NFD = "cafe\u0301"


class StagedNames(Case):
    def test_edit_uses_staged_text_across_spellings(self) -> None:
        with self.drive.change() as change:
            change.write(NFD, "draft")
            change.edit(NFC, "draft", "proof")
            change.edit(NFD, "proof", "final")
        self.assertEqual(self.drive.read_bytes(NFC), b"final")

    def test_edit_finds_moved_file_across_spellings(self) -> None:
        original = self.drive.write("source", "draft").entry
        with self.drive.change() as change:
            change.move(original, NFC)
            change.edit(NFD, "draft", "final")
        self.assertEqual(self.drive.stat(NFC).id, original.id)
        self.assertEqual(self.drive.read_bytes(NFC), b"final")

    def test_move_does_not_let_edit_read_pre_write_text(self) -> None:
        original = self.drive.write(NFC, "old").entry
        with self.drive.change() as change:
            change.write(NFD, "new", base=original.rev)
            change.move(NFC, "destination")
            with self.assertRaises(Invalid):
                change.edit("destination", "old", "wrong")
        self.assertEqual(self.drive.read_bytes("destination"), b"new")

    def test_restore_recognizes_recreated_parent_across_spellings(self) -> None:
        original = self.drive.write(NFC + "/note", "draft").entry
        self.drive.delete(original.path)
        self.drive.delete(NFC)
        with self.drive.change() as change:
            change.mkdir(NFD)
            change.restore(original.path, id=original.id)
        self.assertEqual(self.drive.stat(original.path).id, original.id)
