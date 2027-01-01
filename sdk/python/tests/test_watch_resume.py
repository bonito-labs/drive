"""A resume cursor must belong to the drive history at watch creation."""

from unittest.mock import patch

from support import Case

from bonito_drive import DriveReset


class WatchResume(Case):
    def test_resume_after_restore_even_when_the_cursor_exists_again(self) -> None:
        seq = self.drive.write("first", "").entry.rev
        self.drive.write("second", "")
        # Model a handle opened before a restore. All server replies agree
        # on the new epoch, including the first changes page.
        with patch.object(self.drive, "_epoch", "previous"), self.assertRaises(DriveReset):
            with self.drive.watch(after=seq) as watch:
                next(watch)

    def test_ahead_cursor_cannot_become_valid_before_first_iteration(self) -> None:
        ahead = self.drive.info().seq + 1
        with self.drive.watch(after=ahead) as watch:
            self.drive.write("skipped", "")
            self.drive.write("later", "")
            with self.assertRaises(DriveReset):
                next(watch)
