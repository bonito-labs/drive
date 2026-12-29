"""Owners can tell what an approval would apply before answering."""

from datetime import timedelta

from support import Case

from bonito_drive import Held, HoldResult, Stale


class HoldPreview(Case):
    def test_owner_sees_a_skipped_edit(self) -> None:
        original = self.drive.write("AGENTS.md", "one").entry
        token = self.account.create_token("editor", self.name, kind="sandbox", write=True, ttl=timedelta(hours=1))
        editor = self.connect(token=token.secret)
        with self.assertRaises(Held) as held:
            editor.edit(original.path, "one", "two")

        request = held.exception.hold
        shown = self.drive.held(request)
        self.assertEqual(shown.would, HoldResult(applied=1, stale=0, files=0))
        self.assertEqual(shown.commits[0].outcomes, ("applied",))
        self.assertFalse(shown.commits[0].stale)
        self.assertIsNone(editor.held(request).would)

        self.drive.write(original, "three")
        fresh = self.drive.held(request)
        self.assertEqual(fresh.would, HoldResult(applied=0, stale=1, files=0))
        self.assertTrue(fresh.commits[0].stale)
        self.assertEqual(fresh.commits[0].outcomes, ())
        self.assertEqual(self.drive.settle(request, approve=True, mark=fresh.mark), fresh.would)
        self.assertEqual(self.drive.read_text(original.path), "three")

    def test_grouped_changes_match_the_preview(self) -> None:
        with self.drive.change() as seed:
            for i in range(6):
                seed.write(f"in/{i}", "old")
            seed.write("note.txt", "old\n")
            seed.write("extra", "old")
        note = self.drive.stat("note.txt")
        extra = self.drive.stat("extra")
        agent = self.connect(token=self.account.create_token("editor", self.name, write=True).secret)
        first = agent.change()
        first.write(note, "agent\n", on_conflict="copy")
        first.delete("in")
        second = agent.change()
        second.delete(extra)
        with self.assertRaises(Held) as one:
            first.commit()
        with self.assertRaises(Held) as two:
            second.commit()
        request = one.exception.hold
        self.assertEqual(two.exception.hold, request)

        before = self.drive.held(request)
        self.drive.write(note, "owner\n")
        self.drive.write("in/new", "keep")
        self.drive.write(extra, "keep")
        with self.assertRaises(Stale):
            self.drive.settle(request, approve=True, mark=before.mark)

        shown = self.drive.held(request)
        self.assertEqual(shown.would, HoldResult(applied=1, stale=1, files=6, kept=2))
        applied, skipped = shown.commits
        self.assertEqual(applied.outcomes, ("copied", "unchanged"))
        self.assertTrue(skipped.stale)
        self.assertEqual(self.drive.settle(request, approve=True, mark=shown.mark), shown.would)

        results = first.commit().results
        self.assertEqual(tuple(r.outcome for r in results), applied.outcomes)
        with self.assertRaises(Stale):
            second.commit()
        copy = results[0].copy
        assert copy is not None
        self.assertEqual(self.drive.read_text(copy), "agent\n")
        self.assertEqual(self.drive.read_text("note.txt"), "owner\n")
        self.assertEqual(self.drive.read_text("extra"), "keep")
        self.assertEqual([e.path for e in self.drive.list("in")], ["in/new"])
