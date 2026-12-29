from unittest.mock import patch

from support import Case

from bonito_drive import Held, HeldDetail


class HeldFolders(Case):
    def ask_delete(self, path: str) -> str:
        token = self.account.create_token("robot", self.name, write=True)
        agent = self.connect(token=token.secret)
        with self.assertRaises(Held) as held:
            agent.delete(path)
        return held.exception.hold

    def test_empty_folder_without_files(self) -> None:
        self.drive.mkdir("side")
        rev = self.drive._get("/rules")["rev"]
        self.drive._client.json("PUT", self.drive._at + "/rules", writes=True,
                                body={"rev": rev, "rules": [{"id": "ask-first"}]})
        shown = self.drive.held(self.ask_delete("side"))
        self.assertEqual(shown.goes, ())
        self.assertEqual(shown.deleted_folders, ("side",))
        self.assertFalse(shown.deleted_folders_truncated)

    def test_parent_stays_but_empty_child_goes(self) -> None:
        files = tuple(f"in/files/{i}" for i in range(6))
        with self.drive.change() as change:
            for path in files:
                change.write(path, "before")
            change.mkdir("in/drop")
        hold = self.ask_delete("in")
        first = self.drive.held(hold)
        self.drive.write("in/new", "after")
        shown = self.drive.held(hold)
        self.assertEqual(first.goes, files)
        self.assertEqual(shown.goes, files)
        self.assertEqual(first.deleted_folders, ("in",))
        self.assertEqual(shown.deleted_folders, ("in/drop", "in/files"))
        self.drive.write(self.drive.stat(files[0]), "changed after the request")
        later = self.drive.held(hold)
        self.assertIsNotNone(later.would)
        assert later.would is not None
        self.assertEqual(later.would.files, 5)
        self.assertEqual(later.would.kept, 2)  # the new file and the edited one
        self.assertEqual(later.deleted_folders, ("in/drop",))
        self.assertEqual(self.drive.settle(hold, approve=True, mark=later.mark), later.would)
        self.assertEqual(self.drive.read_text(files[0]), "changed after the request")
        self.assertEqual(self.drive.read_text("in/new"), "after")

    def test_older_and_truncated_replies(self) -> None:
        reply = {
            "hold": {"id": "h", "actor": {}, "files": 1, "paths": ["in/a"], "commits": 1,
                     "created": "2026-01-01T00:00:00Z"},
            "commits": [{"actor": {}, "ops": [{"kind": "delete", "path": "in"}]}],
            "mark": "seen", "goes": ["in/a"],
        }
        with patch.object(self.drive, "_get", return_value=reply):
            old = self.drive.held("h")
        self.assertEqual(old, HeldDetail(old.hold, old.commits, "seen", ("in/a",)))
        self.assertEqual(old.deleted_folders, ())
        self.assertFalse(old.deleted_folders_truncated)

        folders = [f"in/drop/{i:04d}" for i in range(1000)]
        truncated = {**reply, "deleted_folders": folders, "deleted_folders_truncated": True}
        with patch.object(self.drive, "_get", return_value=truncated) as get:
            shown = self.drive.held("h")
        get.assert_called_once_with("/holds/h")
        self.assertEqual(shown.deleted_folders, tuple(folders))
        self.assertTrue(shown.deleted_folders_truncated)
