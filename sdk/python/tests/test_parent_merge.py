"""A conflict policy must not let a path edit follow a moved folder."""

from typing import Literal

from support import Case

from bonito_drive import Invalid


class ParentMoveConflict(Case):
    def check_rotation(self, policy: Literal["copy", "merge"]) -> None:
        with self.drive.change() as seed:
            seed.write("live/report", "draft 1")
            seed.write("next/report", "draft 3")
        report = self.drive.stat("live/report")
        with self.drive.change() as change:
            change.write(report.path, "draft 2", base=report.rev, on_conflict=policy)
            change.move("live", "archive")
            change.move("next", "live")
            refused = False
            try:
                change.edit(report.path, "draft", "final")
            except Invalid:
                refused = True

        self.assertEqual(self.drive.read_bytes("archive/report"), b"draft 2")
        self.assertEqual(self.drive.read_bytes("live/report"), b"draft 3")
        self.assertTrue(refused)

    def test_copy_after_parent_move(self) -> None:
        self.check_rotation("copy")

    def test_merge_after_parent_move(self) -> None:
        self.check_rotation("merge")
