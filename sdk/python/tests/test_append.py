"""Independent rows on a real drive, including competing commits and lost replies."""

from __future__ import annotations

import contextlib
import io
import os
import pathlib
import threading
from concurrent.futures import ThreadPoolExecutor
from typing import Any
from unittest import mock

from support import Case

from bonito_drive import AppendUnconfirmed, Forbidden, Held, Internal, Invalid, NotFound, Stale, TooLarge, Unavailable


class Append(Case):
    def test_readme_example_runs(self) -> None:
        readme = (pathlib.Path(__file__).resolve().parents[1] / "README.md").read_text(encoding="utf-8")
        section = readme.split("## Append independent rows\n", 1)[1].split("\n## ", 1)[0]
        code = section.split("```python\n", 1)[1].split("\n```", 1)[0]
        env = {"BONITO_URL": self.server.url, "BONITO_TOKEN": self.server.token, "BONITO_DRIVE": self.name}
        with mock.patch.dict(os.environ, env), contextlib.redirect_stdout(io.StringIO()) as out:
            exec(code, {})
        self.assertEqual(out.getvalue(), "job,status\n1,done\n2,done\n3,done\n")

    def test_concurrent_batches_and_identical_rows(self) -> None:
        seed = self.drive.write("rows", "header\n", exec=True).entry
        tokens = [self.account.create_token(f"writer-{i}", self.name, write=True) for i in range(4)]
        writers = [self.connect(token=t.secret, session=t.info.label) for t in tokens]
        barrier = threading.Barrier(len(writers), timeout=10)

        def write(i: int) -> list[tuple[int, str]]:
            writer = writers[i]
            barrier.wait()
            # All writers start at exactly the same revision with identical rows.
            first = writer.append(seed, "same", message="first")
            batches = [(first.entry.rev, "same\n")]
            for n in range(5):
                rows = f"{i},{n},a\n{i},{n},b\n"
                saved = writer.append("rows", rows, message="pair")
                batches.append((saved.entry.rev, rows))
            return batches

        with ThreadPoolExecutor(len(writers)) as pool:
            results = list(pool.map(write, range(len(writers))))
        ordered = sorted(batch for batches in results for batch in batches)
        self.assertEqual([rev for rev, _ in ordered], list(range(seed.rev + 1, seed.rev + 25)))
        self.assertEqual(self.drive.read_text("rows"), "header\n" + "".join(rows for _, rows in ordered))
        self.assertEqual([e.id for e in self.drive.list()], [seed.id])
        self.assertTrue(self.drive.stat("rows").exec)
        starts = [e.entry.actor.session for e in self.drive.history(id=seed.id) if e.message == "first"]
        self.assertCountEqual(starts, [f"writer-{i}" for i in range(4)])

    def test_entry_protects_the_original_text_across_retries(self) -> None:
        seed = self.drive.write("rows", "old\n").entry
        latest = self.drive.write(seed, "old\nother\n", exec=True).entry
        saved = self.drive.append(seed, "new")
        self.assertEqual(saved.outcome, "applied")
        self.assertTrue(saved.entry.exec)
        self.assertEqual(self.drive.read_text(saved.entry), "old\nother\nnew\n")
        self.drive.write(saved.entry, "old\nrewritten\n")
        with self.assertRaises(Stale):
            self.drive.append(latest, "wrong")
        self.assertEqual(self.drive.read_text("rows"), "old\nrewritten\n")

    def test_parent_swap_reuses_path_text_and_revision_between_read_and_put(self) -> None:
        with self.drive.change() as change:
            change.write("live/rows", "same\n")
            change.write("next/rows", "same\n")
        seed = self.drive.stat("live/rows")
        proxy = self.proxy()

        def swap(method: str, path: str) -> None:
            if path.endswith("/commits"):
                proxy.fault = lambda *_: None
                with self.drive.change() as move:
                    move.move("live", "away")
                    move.move("next", "live")

        proxy.fault = swap
        with self.assertRaises(Stale):
            self.connect(proxy.url).append("live/rows", "new")
        with self.assertRaises(Stale):
            self.drive.append(seed, "also wrong")
        self.assertEqual(sum(p.endswith("/commits") for _, p in proxy.seen), 1)
        self.assertEqual(self.drive.stat("live/rows").rev, seed.rev)
        self.assertNotEqual(self.drive.stat("live/rows").id, seed.id)
        self.assertEqual(self.drive.read_text("live/rows"), "same\n")
        self.assertEqual(self.drive.read_text("away/rows"), "same\n")

    def test_deleted_entry_cannot_append_to_its_replacement(self) -> None:
        seed = self.drive.write("rows", "same\n").entry
        self.drive.delete(seed)
        replacement = self.drive.write("rows", "same\n").entry
        with self.assertRaises((NotFound, Stale)):
            self.drive.append(seed, "new")
        self.assertEqual(self.drive.stat("rows"), replacement)

    def test_input_and_file_limits(self) -> None:
        with self.assertRaises(NotFound):
            self.drive.append("missing", "row")
        seed = self.drive.write("rows", "").entry
        for bad in ("", "a\0b", "\ud800", b"\xff", b"x\x00"):
            with self.assertRaises(Invalid):
                self.drive.append(seed, bad)
        for i, data in enumerate((b"unfinished", b"a\x00\n", b"\xff\n")):
            bad_file = self.drive.write(f"bad{i}", data).entry
            with self.assertRaises(Invalid):
                self.drive.append(bad_file, "row")
        with self.assertRaises(TooLarge):
            self.drive.append(seed, "é" * 32768)
        batch = "é" * 32767 + "!"
        saved = self.drive.append(seed, batch)
        saved = self.drive.append(saved.entry, b"next\r\n")
        self.assertEqual(self.drive.read_text(saved.entry), batch + "\nnext\r\n")
        base = self.drive.write("large", b"x" * ((32 << 20) - 3) + b"\n").entry
        full = self.drive.append(base, "y").entry
        self.assertEqual(full.size, 32 << 20)
        self.assertEqual(self.drive.read_bytes(full, start=full.size - 3), b"\ny\n")
        with self.assertRaises(TooLarge):
            self.drive.append(full, "\n")

    def test_hold_and_read_only_are_definite(self) -> None:
        self.drive.write("rows", "before\n")
        reader = self.account.create_token("reader", self.name)
        with self.assertRaises(Forbidden):
            self.connect(token=reader.secret).append("rows", "no")
        self.drive._client.json("PUT", self.drive._at + "/rules", body={
            "rev": 0, "rules": [{"id": "own", "what": ["append"], "effect": "hold"}],
        })
        writer = self.account.create_token("writer", self.name, write=True)
        with self.assertRaises(Held) as held:
            self.connect(token=writer.secret).append("rows", "after")
        self.assertEqual(self.drive.read_text("rows"), "before\n")
        hold = self.drive.held(held.exception.hold)
        self.assertEqual(len(hold.commits), 1)
        self.drive.settle(held.exception.hold, approve=True, mark=hold.mark)
        self.assertEqual(self.drive.read_text("rows"), "before\nafter\n")

    def test_lost_reply_replays_only_the_same_request(self) -> None:
        seed = self.drive.write("rows", "").entry
        proxy = self.proxy()
        writer = self.connect(proxy.url, patience=0)

        def lose_first(method: str, path: str) -> str | None:
            if path.endswith("/commits"):
                proxy.fault = lambda *_: None
                return "drop"
            return None

        proxy.fault = lose_first
        with mock.patch.object(writer._client, "send", wraps=writer._client.send) as sends:
            done = writer.append(seed, "once")
        posts = [c.args[2] for c in sends.call_args_list if c.args[1].endswith("/commits")]
        self.assertEqual(len(posts), 2)
        self.assertEqual(posts[0], posts[1])
        self.assertEqual(done.outcome, "applied")
        self.assertEqual(self.drive.read_text("rows"), "once\n")

    def test_lost_reply_then_stale_does_not_start_another_commit(self) -> None:
        seed = self.drive.write("rows", "before\n").entry
        proxy = self.proxy()
        writer = self.connect(proxy.url, session="batch")
        calls = 0

        def interfere(method: str, path: str) -> str | None:
            nonlocal calls
            if path.endswith("/commits"):
                calls += 1
                if calls == 1:
                    # The client cannot tell whether this request arrived.
                    self.drive.write(seed, "before\nother\n")
                    return "refuse"
            return None

        proxy.fault = interfere
        with self.assertRaisesRegex(AppendUnconfirmed, "Do not resend") as lost:
            writer.append(seed, "maybe", message="result")
        self.assertEqual(calls, 2)
        self.assertEqual(lost.exception.base, seed)
        self.assertEqual(lost.exception.added_bytes, 6)
        for hint in (seed.id, "prev_rev 1", "batch", "result", "history"):
            self.assertIn(hint, lost.exception.message)
        self.assertEqual(self.drive.read_text("rows"), "before\nother\n")

    def test_cut_or_malformed_answers_after_save_are_unconfirmed(self) -> None:
        for fault in ("drop", "503", "damage"):
            seed = self.drive.write(fault, "").entry
            proxy = self.proxy()
            proxy.fault = lambda method, path: fault if path.endswith("/commits") else None
            with self.assertRaisesRegex(AppendUnconfirmed, "Do not resend"):
                self.connect(proxy.url).append(seed, "once")
            self.assertEqual(sum(p.endswith("/commits") for _, p in proxy.seen), 1 if fault == "damage" else 2)
            self.assertEqual(self.drive.read_text(fault), "once\n")

    def test_bad_commit_results_and_internal_error_are_not_replayed(self) -> None:
        send = self.drive._client.json
        for fault in ("internal", "missing", "extra", "copied", "wrong_id"):
            seed = self.drive.write(fault, "").entry

            def corrupt(method: str, path: str, *args: Any, **kwargs: Any) -> Any:
                reply = send(method, path, *args, **kwargs)
                if path.endswith("/commits"):
                    if fault == "internal":
                        raise Internal("Try again.")
                    results = reply["results"]
                    if fault == "missing":
                        results.clear()
                    elif fault == "extra":
                        results.extend(results)
                    elif fault == "copied":
                        results[0]["outcome"] = "copied"
                    else:
                        results[0]["entry"]["id"] = "someone-else"
                return reply

            with mock.patch.object(self.drive._client, "json", side_effect=corrupt) as calls:
                with self.assertRaises(AppendUnconfirmed) as lost:
                    self.drive.append(seed, "once")
            self.assertEqual(lost.exception.code, "internal" if fault == "internal" else "unavailable")
            self.assertNotIn("Try again", str(lost.exception))
            self.assertEqual(sum(c.args[1].endswith("/commits") for c in calls.call_args_list), 1)
            self.assertEqual(self.drive.read_text(seed.path), "once\n")

    def test_read_failure_is_before_commit(self) -> None:
        seed = self.drive.write("rows", "").entry
        proxy = self.proxy()
        proxy.fault = lambda method, path: "503" if "/manifest?" in path else None
        with self.assertRaises(Unavailable) as failed:
            self.connect(proxy.url, patience=0).append(seed, "new")
        self.assertNotIsInstance(failed.exception, AppendUnconfirmed)
        self.assertFalse(any(p.endswith("/commits") for _, p in proxy.seen))

    def test_stops_when_contention_outlasts_patience(self) -> None:
        seed = self.drive.write("rows", "").entry
        self.drive.write(seed, "other\n")
        with mock.patch("bonito_drive._drive.APPEND_PATIENCE", 0):
            with self.assertRaisesRegex(Stale, "Nothing was appended"):
                self.drive.append(seed, "not saved")
        self.assertEqual(self.drive.read_text("rows"), "other\n")
