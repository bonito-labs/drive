"""Typed Drive.inputs reader tests against a real server and legacy JSON."""

from __future__ import annotations

import base64
import contextlib
import dataclasses
import io
import secrets
import textwrap
import unittest
from typing import Any
from unittest import mock

from support import Case

import bonito_drive
from bonito_drive import Actor, BadName, Input, InputCommit, Invalid, NotFound, Origin, ReadRef
from bonito_drive._types import parse_origin


class Inputs(Case):
    def _put_raw(
        self, drive: bonito_drive.Drive, path: str, content: str, *, base: int = 0,
        mod_time: str = "", entry_id: str = "", reads: tuple[bonito_drive.Entry, ...] = (),
    ) -> bonito_drive.Entry:
        op: dict[str, Any] = {
            "kind": "put",
            "path": path,
            "base": base,
            "content": {"size": len(content.encode()), "inline": base64.b64encode(content.encode()).decode()},
        }
        if entry_id:
            op["id"] = entry_id
        if mod_time:
            op["mod_time"] = mod_time
        body: dict[str, Any] = {"key": secrets.token_hex(16), "ops": [op]}
        if reads:
            body["reads"] = [{"id": e.id, "rev": e.rev} for e in reads]
        reply = drive._client.json("POST", drive._at + "/commits", body=body, repeatable=True, writes=True)
        return bonito_drive._types.parse(bonito_drive.Entry, reply["results"][0]["entry"])

    def test_moved_and_reused_order_path(self) -> None:
        intake_token = self.account.create_token("intake", self.name, write=True).secret
        reviewer_token = self.account.create_token("reviewer", self.name, write=True).secret
        intake = self.connect(token=intake_token, session="intake")
        reviewer = self.connect(token=reviewer_token, session="reviewer")

        live = "orders/live/order.txt"
        queued = "orders/print/order.txt"
        review_path = "orders/review.md"
        initial = "order: 1187\nquantity: 400\n"

        order = intake.write(live, initial).entry
        with intake.change("Review initial order") as change:
            change.record_reads(order)
            change.write(review_path, "Order 1187: 400 copies\n")
        assert change.result is not None
        review = change.result.results[0].entry

        fresh = intake.inputs(review)
        self.assertIsInstance(fresh, Origin)
        self.assertFalse(fresh.changed)
        self.assertFalse(fresh.incomplete)
        self.assertIsNotNone(fresh.commit)
        assert fresh.commit is not None
        self.assertEqual(fresh.commit.seq, review.rev)
        self.assertEqual(fresh.commit.actor.label, "intake")
        self.assertEqual(fresh.commit.actor.session, "intake")
        self.assertEqual(fresh.commit.message, "Review initial order")
        self.assertEqual(fresh.commit.reads, (ReadRef(id=order.id, rev=order.rev),))
        self.assertEqual(len(fresh.inputs), 1)
        self.assertEqual(fresh.inputs[0].id, order.id)
        self.assertEqual(fresh.inputs[0].rev, order.rev)
        self.assertEqual(fresh.inputs[0].path, live)
        self.assertEqual(fresh.inputs[0].was, "")
        self.assertEqual(fresh.inputs[0].state, "current")

        # Move the order and reuse its old path with an identical template.
        reviewer.move(order, queued)
        template = reviewer.write(live, initial).entry
        self.assertNotEqual(template.id, order.id)

        moved = reviewer.inputs(review_path)
        self.assertFalse(moved.changed)
        self.assertEqual(moved.inputs[0].id, order.id)
        self.assertEqual(moved.inputs[0].path, queued)
        self.assertEqual(moved.inputs[0].was, "")
        self.assertEqual(moved.inputs[0].state, "current")
        self.assertIsNotNone(moved.inputs[0].now)
        assert moved.inputs[0].now is not None
        self.assertEqual(moved.inputs[0].now.id, order.id)

        # Update the real moved order; the review now points to the moved changed order.
        updated = reviewer.edit(order, "quantity: 400", "quantity: 1400").entry
        stale = reviewer.inputs(review)
        self.assertTrue(stale.changed)
        self.assertFalse(stale.incomplete)
        source, = stale.inputs
        self.assertEqual(source.id, order.id)
        self.assertEqual(source.rev, order.rev)
        self.assertEqual(source.path, queued)
        self.assertEqual(source.was, "")
        self.assertEqual(source.state, "changed")
        assert source.now is not None
        self.assertEqual(source.now.id, order.id)
        self.assertEqual(source.now.rev, updated.rev)

        # Refresh the review against the moved order; editing the reused path must not stale it.
        with reviewer.change("Review updated order") as refresh:
            refresh.record_reads(updated)
            refresh.write(review, "Order 1187: 1400 copies\n")
        reviewer.edit(template, "quantity: 400", "quantity: 999")
        verified = reviewer.inputs(review_path)
        self.assertFalse(verified.changed)
        self.assertEqual(verified.inputs[0].id, order.id)
        self.assertEqual(verified.inputs[0].rev, updated.rev)
        self.assertEqual(verified.inputs[0].path, queued)

    def test_changed_recommendation_and_entry_pinning(self) -> None:
        source_path = "data/metrics.csv"
        rec_path = "notes/recommendation.md"

        src_v1 = self.drive.write(source_path, "churn,0.02\n").entry
        with self.drive.change("First recommendation") as c1:
            c1.record_reads(src_v1)
            c1.write(rec_path, "Keep plan.\n")
        assert c1.result is not None
        rec_v1 = c1.result.results[0].entry

        src_v2 = self.drive.write(src_v1, "churn,0.09\n").entry
        with self.drive.change("Revised recommendation") as c2:
            c2.record_reads(src_v2)
            c2.write(rec_v1, "Investigate retention.\n")
        assert c2.result is not None
        rec_v2 = c2.result.results[0].entry

        # Mode-only change keeps pointing back to rec_v2's content writer.
        rec_mode = self.drive.write(rec_v2, "Investigate retention.\n", exec=True).entry
        src_v3 = self.drive.write(src_v2, "churn,0.14\n").entry

        # Entry pins rec_v1 even after rec_v2, mode change, and a path move.
        self.drive.move(rec_mode, "archive/recommendation.md")
        self.drive.write(rec_path, "Unrelated replacement.\n")

        old_origin = self.drive.inputs(rec_v1)
        assert old_origin.commit is not None
        self.assertEqual(old_origin.commit.seq, rec_v1.rev)
        self.assertEqual(old_origin.commit.message, "First recommendation")
        self.assertTrue(old_origin.changed)
        self.assertEqual(old_origin.inputs[0].id, src_v1.id)
        self.assertEqual(old_origin.inputs[0].rev, src_v1.rev)
        self.assertEqual(old_origin.inputs[0].state, "changed")
        assert old_origin.inputs[0].now is not None
        self.assertEqual(old_origin.inputs[0].now.rev, src_v3.rev)

        mode_origin = self.drive.inputs(rec_mode)
        assert mode_origin.commit is not None
        self.assertEqual(mode_origin.commit.seq, rec_v2.rev)
        self.assertEqual(mode_origin.inputs[0].rev, src_v2.rev)

        latest_origin = self.drive.inputs(rec_v1, rev=0)
        assert latest_origin.commit is not None
        self.assertEqual(latest_origin.commit.seq, rec_v2.rev)
        self.assertEqual(latest_origin.inputs[0].rev, src_v2.rev)

        replacement_origin = self.drive.inputs(rec_path)
        self.assertEqual(replacement_origin.inputs, ())
        self.assertFalse(replacement_origin.changed)
        self.assertNotEqual(replacement_origin.entry.id, rec_v1.id)

        # Path lookup sends the rev observed from stat so a concurrent write cannot swap it.
        with mock.patch.object(self.drive, "_get", wraps=self.drive._get) as spy:
            self.drive.inputs(rec_path, rev=None)
        self.assertEqual(spy.call_args_list[-1].args[0], "/inputs")
        self.assertEqual(spy.call_args_list[-1].args[1], {"id": replacement_origin.entry.id, "rev": replacement_origin.entry.rev})

    def test_ambiguous_restore_tie_does_not_guess_attribution(self) -> None:
        alpha = self.connect(token=self.account.create_token("alpha", self.name, write=True).secret, session="alpha")
        beta = self.connect(token=self.account.create_token("beta", self.name, write=True).secret, session="beta")

        source = alpha.write("private/source.txt", "one\n").entry
        stamp = "2026-12-28T10:00:00Z"
        first = self._put_raw(alpha, "reports/out.md", "A", reads=(source,), mod_time=stamp)

        # Push the first writer past the initial 20-entry history window.
        for _ in range(10):
            alpha.move("reports/out.md", "reports/tmp.md")
            alpha.move("reports/tmp.md", "reports/out.md")

        alpha.write(source, "two\n")
        current = alpha.stat("reports/out.md")
        replaced = beta.write(current, "B").entry
        self._put_raw(beta, "reports/out.md", "A", base=replaced.rev, mod_time=stamp, entry_id=first.id)
        # Change to C first so restoring rev=first.rev creates a real restore op.
        third = alpha.write(alpha.stat("reports/out.md"), "C").entry
        restored = alpha.restore(third, rev=first.rev).entry

        origin = alpha.inputs(restored)
        self.assertTrue(origin.incomplete)
        self.assertFalse(origin.changed)
        self.assertIsNone(origin.commit)
        self.assertEqual(origin.inputs, ())
        self.assertEqual(origin.entry.rev, restored.rev)
        self.assertEqual(origin.entry.actor, Actor())

        # Asking directly about the original revision still resolves it cleanly.
        pinned = alpha.inputs(first)
        self.assertFalse(pinned.incomplete)
        assert pinned.commit is not None
        self.assertEqual(pinned.commit.seq, first.rev)
        self.assertEqual(pinned.commit.actor.label, "alpha")
        self.assertTrue(pinned.changed)
        self.assertEqual(pinned.inputs[0].rev, source.rev)

    def test_missing_sources_and_prefix_scope_semantics(self) -> None:
        secret = self.drive.write("private/secret.csv", "s1\n").entry
        inside = self.drive.write("reports/data.csv", "d1\n").entry
        deleted = self.drive.write("reports/old.csv", "o1\n").entry
        with self.drive.change("Build report") as change:
            change.record_reads(secret, inside, deleted)
            change.write("reports/summary.md", "summary\n")
        assert change.result is not None
        summary = change.result.results[0].entry

        self.drive.delete(deleted)
        self.drive.move(inside, "private/moved.csv")

        scoped = self.connect(token=self.account.create_token("scoped", self.name, folder="reports", write=False).secret)
        origin = scoped.inputs("reports/summary.md")
        self.assertTrue(origin.changed)
        self.assertFalse(origin.incomplete)
        assert origin.commit is not None
        self.assertEqual(origin.commit.seq, summary.rev)
        # private/secret.csv and moved-out reports/data.csv are not visible now, so the server omits them.
        # Deleted reports/old.csv stays visible as gone without a now entry.
        self.assertEqual({item.id for item in origin.inputs}, {deleted.id})
        self.assertEqual({item.id for item in origin.commit.reads}, {deleted.id})
        gone_item, = origin.inputs
        self.assertEqual(gone_item.state, "gone")
        self.assertIsNone(gone_item.now)
        self.assertEqual(gone_item.path, "reports/old.csv")

        # Move summary outside and back with matching bytes; scoped reader sees a gap -> incomplete.
        self.drive.move(summary, "private/summary.md")
        outside = self.drive.stat("private/summary.md")
        outside_b = self.drive.write(outside, "other\n").entry
        stamp = summary.mod_time.isoformat().replace("+00:00", "Z")
        self._put_raw(self.drive, "private/summary.md", "summary\n", base=outside_b.rev, mod_time=stamp, entry_id=summary.id)
        self.drive.move("private/summary.md", "reports/summary.md")
        self.drive.write("reports/note.txt", "unrelated\n")

        gap = scoped.inputs("reports/summary.md")
        self.assertTrue(gap.incomplete)
        self.assertFalse(gap.changed)
        self.assertIsNone(gap.commit)
        self.assertEqual(gap.inputs, ())
        self.assertEqual(gap.entry.actor, Actor())

    def test_validation_and_missing_targets(self) -> None:
        folder = self.drive.mkdir("docs").entry
        file_entry = self.drive.write("docs/note.md", "hello\n").entry
        for target in ("docs", folder):
            with self.assertRaises(Invalid):
                self.drive.inputs(target)
        with self.assertRaises((BadName, Invalid)):
            self.drive.inputs("")
        with self.assertRaises(NotFound):
            self.drive.inputs("docs/missing.md")
        for bad_rev in (-1, True, False, "2"):
            with self.assertRaises(Invalid):
                self.drive.inputs(file_entry, rev=bad_rev)  # type: ignore[arg-type]
        for bad_entry in (dataclasses.replace(file_entry, id=""), dataclasses.replace(file_entry, rev=0)):
            with self.assertRaises(Invalid):
                self.drive.inputs(bad_entry)

    def test_docstring_example_runs(self) -> None:
        assert bonito_drive.Drive.inputs.__doc__ is not None
        code = textwrap.dedent(bonito_drive.Drive.inputs.__doc__.split("::\n", 1)[1])
        with contextlib.redirect_stdout(io.StringIO()) as out:
            exec(code, {"drive": self.drive})
        self.assertEqual(out.getvalue(), "")


class InputsLegacyWire(unittest.TestCase):
    def test_old_and_sparse_responses(self) -> None:
        entry_wire = {
            "id": "ent_out",
            "parent": "root",
            "name": "out.md",
            "path": "out.md",
            "kind": "file",
            "rev": 3,
            "size": 4,
            "mod_time": "2026-12-28T10:00:00Z",
            "actor": {"user": "", "name": ""},
            "future_entry_field": True,
        }
        payloads: dict[str, dict[str, Any]] = {
            "legacy_minimal": {
                "entry": entry_wire,
                "commit": {"seq": 3, "actor": {"user": "u1", "name": "Ada"}, "time": ""},
                "inputs": None,
                "future_origin_field": "ignored",
            },
            "gone_no_path": {
                "entry": entry_wire,
                "commit": None,
                "inputs": [{"id": "ent_hidden", "rev": 1, "state": "gone", "future_input": 1}],
                "changed": True,
            },
            "zero_commit_incomplete": {
                "entry": entry_wire,
                "commit": {"seq": 0, "actor": {"user": "", "name": ""}, "time": "0001-01-01T00:00:00Z"},
                "inputs": [],
                "changed": False,
                "incomplete": True,
            },
            "zero_time_real_commit": {
                "entry": entry_wire,
                "commit": {"seq": 5, "actor": {"user": "u1", "name": "Ada"}, "time": "0001-01-01T00:00:00Z"},
                "inputs": [
                    {
                        "id": "ent_order",
                        "rev": 2,
                        "path": "orders/print/order.txt",
                        "was": "orders/live/order.txt",
                        "state": "changed",
                    },
                ],
                "changed": True,
            },
        }
        legacy = parse_origin(payloads["legacy_minimal"])
        self.assertFalse(legacy.incomplete)
        self.assertFalse(legacy.changed)
        self.assertEqual(legacy.inputs, ())
        self.assertEqual(legacy.commit, InputCommit(seq=3, actor=Actor(user="u1", name="Ada")))

        gone = parse_origin(payloads["gone_no_path"])
        self.assertIsNone(gone.commit)
        self.assertTrue(gone.changed)
        self.assertEqual(gone.inputs, (Input(id="ent_hidden", rev=1, state="gone", path="", was="", now=None),))

        inc = parse_origin(payloads["zero_commit_incomplete"])
        self.assertTrue(inc.incomplete)
        self.assertFalse(inc.changed)
        self.assertIsNone(inc.commit)
        self.assertEqual(inc.inputs, ())
        self.assertEqual(inc.entry.actor, Actor())

        zero_t = parse_origin(payloads["zero_time_real_commit"])
        assert zero_t.commit is not None
        self.assertEqual(zero_t.commit.seq, 5)
        self.assertIsNone(zero_t.commit.time)
        self.assertTrue(zero_t.changed)
        self.assertEqual(
            zero_t.inputs,
            (Input(id="ent_order", rev=2, state="changed", path="orders/print/order.txt", was="orders/live/order.txt"),),
        )


if __name__ == "__main__":
    unittest.main()
