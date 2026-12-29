"""A print order can move while another file takes its name, bytes and revision."""

from datetime import timedelta

from support import Case

from bonito_drive import (
    Change, EditAmbiguous, EditNotFound, Entry, Forbidden, Held, HoldResult, Invalid, NotFound, Stale, Unavailable,
)

ORDER = b"order: 1187\r\nquantity: 400\r\nfinish: none\r\n"
JOB = b"press: 3\nquantity: 400\n"
OLD, NEW = "\nquantity: 400\n", "\nquantity: 1400\n"


class EntryBatch(Case):
    def setUp(self) -> None:
        super().setUp()
        self.token = self.account.create_token("press", self.name, kind="sandbox", write=True, ttl=timedelta(hours=1))
        self.editor = self.connect(token=self.token.secret)
        with self.drive.change() as seed:
            seed.write("live/order", ORDER)
            seed.write("next/order", ORDER)
            seed.write("job", JOB)
        self.order, self.job = self.editor.stat("live/order"), self.editor.stat("job")
        self.template = self.editor.stat("next/order")
        self.assertEqual((self.editor.read_bytes(self.order), self.editor.read_bytes(self.job)), (ORDER, JOB))

    def check_file(self, path: str, original: Entry, content: bytes) -> None:
        current = self.drive.stat(path)
        self.assertEqual(current.id, original.id)
        self.assertEqual(self.drive.read_bytes(current), content)

    def rotate(self) -> Entry:
        with self.drive.change() as swap:
            swap.move("live", "queue")
            swap.move("next", "live")
        other = self.drive.stat(self.order.path)
        self.assertEqual(other.id, self.template.id)
        self.assertNotEqual(other.id, self.order.id)
        self.assertEqual((other.rev, other.cid), (self.order.rev, self.order.cid))
        return other

    def test_edit_uses_latest_text_and_keeps_the_recorded_inputs(self) -> None:
        other = self.rotate()
        current = self.drive.stat("queue/order")
        foil = ORDER.replace(b"none", b"foil")
        self.drive.write(current, foil, exec=True)
        with self.editor.change("Increase the run") as change:
            change.record_reads(self.order, self.job)
            change.edit(self.order, OLD, NEW)
            change.edit(self.job, OLD, NEW)
        done = change.commit()
        self.assertEqual([(r.entry.id, r.entry.rev) for r in done.results],
                         [(self.order.id, done.seq), (self.job.id, done.seq)])
        self.assertTrue(done.results[0].entry.exec)
        self.assertEqual(self.drive.read_bytes(current.path), foil.replace(b"400", b"1400"))
        self.check_file("job", self.job, JOB.replace(b"400", b"1400"))
        self.assertEqual(self.drive.stat(other.path), other)
        self.assertEqual(self.drive.read_bytes(other.path), ORDER)
        self.assertEqual(self.drive._get(f"/commits/{done.seq}")["reads"],
                         [{"id": e.id, "rev": e.rev} for e in (self.order, self.job)])

    def test_path_and_entry_can_intentionally_edit_different_orders(self) -> None:
        self.drive.move(self.order, "proof")
        replacement = self.drive.write(self.order.path, ORDER).entry
        with self.editor.change() as change:
            change.edit(self.order.path, "none", "linen")
            change.edit(self.order, "none", "foil")
        self.check_file("proof", self.order, ORDER.replace(b"none", b"foil"))
        self.check_file(self.order.path, replacement, ORDER.replace(b"none", b"linen"))
        self.assertNotIn("reads", self.drive._get(f"/commits/{change.commit().seq}"))

    def test_rename_and_parent_move_in_one_change(self) -> None:
        with self.editor.change() as change:
            change.move(self.order, "live/proof")
            change.write(self.order.path, ORDER)
            change.move("live", "queue")
            change.move("next", "live")
            change.edit(self.order, OLD, NEW)
            change.edit("queue/proof", "none", "foil")
            change.edit(self.order, "foil", "gold")
            change.edit(self.job, OLD, NEW)
        done = change.commit()
        self.assertEqual([r.entry.id for r in done.results[-2:]], [self.order.id, self.job.id])
        self.check_file("queue/proof", self.order, ORDER.replace(b"400", b"1400").replace(b"none", b"gold"))
        self.check_file("queue/order", done.results[1].entry, ORDER)
        self.check_file("live/order", self.template, ORDER)
        self.check_file("job", self.job, JOB.replace(b"400", b"1400"))

    def test_edit_follows_a_staged_put_by_id_after_name_reuse(self) -> None:
        with self.editor.change() as change:
            change.write(self.order, ORDER.replace(b"none", b"foil"))
            change.move(self.order, "proof")
            change.write(self.order.path, ORDER)
            change.edit(self.order, "foil", "gold")
            change.edit(self.order.path, "none", "linen")
        self.check_file("proof", self.order, ORDER.replace(b"none", b"gold"))
        self.assertEqual(self.drive.read_bytes("live/order"), ORDER.replace(b"none", b"linen"))

    def test_intervening_job_edit_does_not_hide_a_parent_move(self) -> None:
        with self.editor.change() as change:
            change.edit(self.order, OLD, NEW)
            change.edit(self.job, OLD, NEW)
            change.move("live", "queue")
            change.move("next", "live")
            with self.assertRaises(Invalid):
                change.edit("live/order", "none", "wrong")
            change.edit(self.template, "none", "linen")
            change.edit(self.order, "none", "gold")
        self.check_file("queue/order", self.order, ORDER.replace(b"400", b"1400").replace(b"none", b"gold"))
        self.check_file("live/order", self.template, ORDER.replace(b"none", b"linen"))
        self.check_file("job", self.job, JOB.replace(b"400", b"1400"))

    def test_non_unique_or_changed_quantity_aborts_both_edits(self) -> None:
        other = self.rotate()
        for error, value in ((EditNotFound, b"4000"), (EditAmbiguous, b"400\r\nquantity: 400")):
            current = self.drive.write(self.drive.stat("queue/order"), ORDER.replace(b"400", value)).entry
            with self.assertRaises(error):
                with self.editor.change() as change:
                    change.edit(self.job, OLD, NEW)
                    change.edit(self.order, OLD, NEW)
            self.assertEqual(self.drive.info().seq, current.rev)
            self.assertEqual(self.drive.read_bytes(current.path), ORDER.replace(b"400", value))
            self.assertEqual(self.drive.stat(other.path), other)
            self.assertEqual(self.drive.stat(self.job.path), self.job)
        with self.editor.change() as change:
            change.edit(self.order, "quantity: 400\n", "quantity: 1400\n", all=True)
        self.assertEqual(self.drive.read_bytes("queue/order"), ORDER.replace(b"400", b"1400\r\nquantity: 1400"))

    def test_parent_swap_after_staging_refuses_the_whole_commit(self) -> None:
        change = self.editor.change()
        change.edit(self.job, OLD, NEW)
        change.edit(self.order, OLD, NEW)
        other = self.rotate()
        seq = self.drive.info().seq
        with self.assertRaises(Stale) as refused:
            change.commit()
        self.assertEqual(refused.exception.op, 1)
        self.assertEqual(self.drive.info().seq, seq)
        self.assertEqual(self.drive.stat(other.path), other)
        self.check_file("queue/order", self.order, ORDER)
        self.check_file("job", self.job, JOB)

    def test_competing_quantity_after_staging_never_rebases_one_edit(self) -> None:
        change = self.editor.change()
        change.edit(self.order, OLD, NEW)
        change.edit(self.job, OLD, NEW)
        competing = JOB.replace(b"400", b"600")
        latest = self.drive.write(self.job, competing).entry
        with self.assertRaises(Stale):
            change.commit()
        self.assertEqual(self.drive.info().seq, latest.rev)
        self.check_file(self.order.path, self.order, ORDER)
        self.check_file(self.job.path, self.job, competing)

    def test_only_fold_into_a_put_that_guards_the_same_id(self) -> None:
        change = self.editor.change()
        change.write(self.order.path, ORDER, base=self.order.rev)
        with self.assertRaises(Invalid):
            change.edit(self.order, OLD, NEW)
        change = self.editor.change()
        change.write(self.order, ORDER, on_conflict="copy")
        with self.assertRaises(Invalid):
            change.edit(self.order, OLD, NEW)

    def test_deleted_order_never_falls_back_to_its_old_name(self) -> None:
        self.drive.delete(self.order)
        other = self.drive.write(self.order.path, ORDER).entry
        with self.assertRaises(NotFound):
            self.editor.change().edit(self.order, OLD, NEW)
        self.assertEqual(self.drive.stat(other.path), other)

    def test_lost_reply_replays_the_same_two_edits(self) -> None:
        proxy = self.proxy()
        editor = self.connect(proxy.url, self.token.secret, patience=0)
        change = editor.change(key="press-1187")
        change.record_reads(self.order, self.job)
        change.edit(self.order, OLD, NEW)
        change.edit(self.job, OLD, NEW)
        proxy.fault = lambda m, p: "drop" if p.endswith("/commits") else None
        with self.assertRaises(Unavailable):
            change.commit()
        applied = self.drive.info().seq
        self.drive.move("live", "queue")
        other = self.drive.write(self.order.path, ORDER).entry
        proxy.fault = lambda m, p: None
        proxy.seen.clear()
        done = change.commit()
        self.assertEqual(proxy.seen, [("POST", f"/v1/drives/{editor.id}/commits")])
        self.assertEqual(done.seq, applied)
        self.assertEqual([r.entry.id for r in done.results], [self.order.id, self.job.id])
        self.assertEqual(self.drive.info().seq, other.rev)
        self.assertEqual(self.drive.stat(other.path), other)
        self.check_file("queue/order", self.order, ORDER.replace(b"400", b"1400"))
        self.check_file("job", self.job, JOB.replace(b"400", b"1400"))

    def held_batch(self, order_path: str = "live/order") -> tuple[Change, str]:
        # A sandbox needs approval to change AGENTS.md.
        instructions = self.drive.write("AGENTS.md", JOB).entry
        change = self.editor.change()
        change.edit(instructions, OLD, NEW)
        change.edit(self.order, OLD, NEW)
        with self.assertRaises(Held) as first:
            change.commit()
        with self.assertRaises(Held) as retry:
            change.commit()
        request = first.exception.hold
        self.assertEqual(retry.exception.hold, request)
        self.assertEqual([(h.id, h.commits) for h in self.drive.holds()], [(request, 1)])
        shown = self.drive.held(request)
        self.assertEqual(shown.would, HoldResult(applied=1, stale=0, files=0))
        self.assertEqual(shown.commits[0].outcomes, ("applied", "applied"))
        self.assertEqual([(op["id"], op["path"], op["base"]) for op in shown.commits[0].ops], [
            (instructions.id, instructions.path, instructions.rev), (self.order.id, order_path, self.order.rev),
        ])
        self.assertEqual(self.drive.read_bytes("AGENTS.md"), JOB)
        return change, request

    def test_one_approval_for_both_files(self) -> None:
        other = self.rotate()
        change, request = self.held_batch("queue/order")
        self.check_file("queue/order", self.order, ORDER)
        shown = self.drive.held(request)
        self.assertEqual(self.drive.settle(request, approve=True, mark=shown.mark), shown.would)
        done = change.commit()
        self.assertEqual(self.drive.info().seq, done.seq)
        self.assertEqual(self.drive.holds(), [])
        self.assertEqual(self.drive.stat(other.path), other)
        self.check_file("queue/order", self.order, ORDER.replace(b"400", b"1400"))
        self.assertEqual(self.drive.read_bytes("AGENTS.md"), JOB.replace(b"400", b"1400"))

    def test_swap_while_held_skips_the_whole_batch(self) -> None:
        change, request = self.held_batch()
        other = self.rotate()
        shown = self.drive.held(request)
        self.assertEqual(shown.would, HoldResult(applied=0, stale=1, files=0))
        self.assertEqual(self.drive.settle(request, approve=True, mark=shown.mark), shown.would)
        with self.assertRaises(Stale):
            change.commit()
        self.assertEqual(self.drive.holds(), [])
        self.assertEqual(self.drive.stat(other.path), other)
        self.check_file("queue/order", self.order, ORDER)
        self.assertEqual(self.drive.read_bytes("AGENTS.md"), JOB)

    def test_refusal_is_final_on_retry(self) -> None:
        change, request = self.held_batch()
        seq = self.drive.info().seq
        self.drive.settle(request, approve=False)
        with self.assertRaises(Forbidden):
            change.commit()
        self.assertEqual(self.drive.holds(), [])
        self.assertEqual(self.drive.info().seq, seq)
        self.assertEqual(self.drive.read_bytes(self.order.path), ORDER)
        self.assertEqual(self.drive.read_bytes("AGENTS.md"), JOB)
