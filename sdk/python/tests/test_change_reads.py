"""Only the exact file versions named on a change are sent as its inputs."""

from dataclasses import replace
from unittest.mock import patch

from support import Case

from bonito_drive import Invalid, KeyReused, Unavailable


class ChangeReads(Case):
    def test_retry_after_replacement_with_the_same_bytes_and_revision(self) -> None:
        with self.drive.change() as seed:
            seed.write("live/a", "one")
            seed.write("next/a", "one")
            seed.write("b", "two")
        a, b = self.drive.stat("live/a"), self.drive.stat("b")
        self.drive.move("live", "archive")
        self.drive.move("next", "live")
        other = self.drive.stat("live/a")
        self.assertEqual((other.rev, other.cid), (a.rev, a.cid))
        self.assertNotEqual(other.id, a.id)

        proxy = self.proxy()
        writer = self.connect(proxy.url, patience=0)
        change = writer.change(key="report")
        change.record_reads(a, b)
        change.write("result", "one two")
        proxy.fault = lambda m, p: "drop" if p.endswith("/commits") else None
        with self.assertRaises(Unavailable):
            change.commit()
        applied = self.drive.info().seq
        self.drive.write(b, "updated")
        proxy.fault = lambda m, p: None
        done = change.commit()
        self.assertEqual(done.seq, applied)
        commit = self.drive._get(f"/commits/{applied}")
        self.assertEqual(commit["reads"], [{"id": a.id, "rev": a.rev}, {"id": b.id, "rev": b.rev}])

        retry = writer.change(key="report")
        retry.write("result", "one two")
        retry.record_reads(a)
        retry.record_reads(b, a)
        self.assertEqual(retry.commit(), done)
        wrong = writer.change(key="report")
        wrong.write("result", "one two")
        wrong.record_reads(other, b)
        with self.assertRaises(KeyReused):
            wrong.commit()
        self.assertEqual(self.drive.info().seq, applied + 1)

    def test_versions_are_distinct_and_only_sent_on_this_change(self) -> None:
        first = self.drive.write("input", "before").entry
        second = self.drive.write(first, "after").entry
        with self.drive.change() as change:
            change.record_reads(first, second, first)
            change.write("diff", "changed")
        assert change.result is not None
        commit = self.drive._get(f"/commits/{change.result.seq}")
        self.assertEqual(commit["reads"], [{"id": first.id, "rev": first.rev}, {"id": first.id, "rev": second.rev}])
        with self.assertRaises(Invalid):
            change.record_reads(second)
        self.drive.read_text(second)
        with patch.object(self.drive._client, "json", wraps=self.drive._client.json) as send:
            self.drive.write("unrelated", "other")
        self.assertNotIn("reads", send.call_args.kwargs["body"])

    def test_inputs_are_not_operations_and_invalid_batches_add_nothing(self) -> None:
        entry = self.drive.write("folder/input", "text").entry
        folder = self.drive.stat("folder")
        with self.drive.change() as empty:
            empty.record_reads(entry)
        self.assertIsNone(empty.result)
        with self.assertRaises(Invalid):
            empty.commit()
        with self.drive.change() as change:
            for bad in (folder, replace(entry, deleted=True), replace(entry, id=""), replace(entry, rev=0)):
                with self.assertRaises(Invalid):
                    change.record_reads(entry, bad)
            change.write("other", "text")
        assert change.result is not None
        self.assertNotIn("reads", self.drive._get(f"/commits/{change.result.seq}"))
