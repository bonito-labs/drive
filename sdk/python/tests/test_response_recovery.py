"""Recover interrupted replies using the original operation or a saved cursor."""

import unittest
from concurrent.futures import ThreadPoolExecutor
from datetime import timedelta
from itertools import islice

from support import Case, Server

from bonito_drive import (
    Change, Commit, Committed, Entry, Held, HoldResult, Unavailable, Watcher, Written, connect_account,
)


class CommitReplies(Case):
    """The writer gives up immediately. A separate client sees what actually landed."""

    def setUp(self) -> None:
        super().setUp()
        self.link = self.proxy()
        self.writer = self.connect(self.link.url, patience=0)
        self.request = ("POST", f"/v1/drives/{self.writer.id}/commits")

    def interrupt(self, change: Change) -> None:
        self.link.fault = lambda method, path: "drop" if (method, path) == self.request else None
        with self.assertRaises(Unavailable):
            change.commit()
        self.assertIsNone(change.result)
        self.assertEqual(self.link.seen.count(self.request), 1)
        self.link.fault = lambda *_: None

    def recover(self, change: Change, expected: Committed) -> Committed:
        receipt = change.commit()
        self.assertEqual(receipt, expected)
        self.assertEqual(change.commit(), receipt)  # Now the answer is cached.
        self.assertEqual(self.link.seen.count(self.request), 2)
        return receipt

    def test_new_file(self) -> None:
        path = "sample.bin"
        data = b"\x00new file\r\n\xff"
        message = "create sample"
        change = self.writer.change(message, key="create-sample")
        change.write(path, data)
        self.interrupt(change)

        saved = self.drive.stat(path)
        self.assertTrue(saved.id)
        self.assertEqual(saved.rev, 1)
        self.assertEqual(self.drive.read_bytes(saved), data)
        expected = Committed(saved.rev, (Written("applied", saved),))

        self.recover(change, expected)
        self.assertEqual(self.drive.info().seq, saved.rev)
        self.assertEqual(list(self.drive.list()), [saved])
        self.assertEqual(self.drive.read_bytes(path), data)
        self.assertEqual([(e.seq, e.entry, e.message) for e in self.drive.history()], [(saved.rev, saved, message)])

    def test_guarded_overwrite_after_another_save(self) -> None:
        original = self.drive.write("sample.bin", b"before").entry
        payload = b"\x00revised\xff\r\n"
        change = self.writer.change("replace sample", key="replace-sample")
        change.write(original, payload, base=original.rev)
        self.interrupt(change)

        saved = self.drive.stat(original.path)
        self.assertEqual((saved.id, saved.rev), (original.id, original.rev + 1))
        self.assertEqual(self.drive.read_bytes(saved), payload)
        expected = Committed(saved.rev, (Written("applied", saved),))

        # A fresh overwrite would now be stale. Replay must return the old receipt.
        later = self.drive.write(saved, b"later", message="later revision").entry
        receipt = self.recover(change, expected)
        self.assertEqual(self.drive.read_bytes(receipt.results[0].entry), payload)
        self.assertEqual(self.drive.stat(original.path), later)
        self.assertEqual(self.drive.read_bytes(original.path), b"later")
        self.assertEqual(self.drive.info().seq, later.rev)
        self.assertEqual(
            [(event.seq, event.entry, event.message) for event in self.drive.changes(after=original.rev)],
            [(saved.rev, saved, "replace sample"), (later.rev, later, "later revision")],
        )

    def test_atomic_move_and_staged_edit(self) -> None:
        original = self.drive.write("current.txt", b"first release\r\n").entry
        change = self.writer.change("publish release", key="publish-second")
        change.move(original, "previous.txt")
        change.write(original.path, b"second draft\r\n")
        change.edit(original.path, "draft", "release")
        self.assertEqual(list(self.drive.list()), [original])
        self.interrupt(change)

        seq = original.rev + 1
        previous = self.drive.stat("previous.txt")
        current = self.drive.stat(original.path)
        self.assertEqual(self.drive.info().seq, seq)
        self.assertEqual((previous.id, previous.rev), (original.id, seq))
        self.assertTrue(current.id)
        self.assertNotEqual(current.id, original.id)
        self.assertEqual(current.rev, seq)
        self.assertEqual(self.drive.read_bytes(previous), b"first release\r\n")
        self.assertEqual(self.drive.read_bytes(current), b"second release\r\n")
        expected = Committed(seq, (Written("applied", previous), Written("applied", current)))

        # A second writer now owns the latest revision of the reused name.
        later = self.drive.write(current, b"third release\n", message="follow-up").entry
        self.assertEqual((later.id, later.rev), (current.id, seq + 1))
        receipt = self.recover(change, expected)
        self.assertEqual(self.drive.info().seq, later.rev)
        self.assertEqual(list(self.drive.list()), [later, previous])
        self.assertEqual(self.drive.read_bytes(previous.path), b"first release\r\n")
        self.assertEqual(self.drive.read_bytes(receipt.results[1].entry), b"second release\r\n")
        self.assertEqual(self.drive.read_bytes(original.path), b"third release\n")
        self.assertEqual(
            [(e.seq, e.kind, e.entry, e.message) for e in self.drive.changes(after=original.rev)],
            [
                (seq, "move", previous, "publish release"),
                (seq, "put", current, "publish release"),
                (later.rev, "put", later, "follow-up"),
            ],
        )

    def test_conflict_copy_after_a_rename(self) -> None:
        base = self.drive.write("sample.bin", b"\x00base").entry
        theirs, mine = b"\x00theirs\xff", b"\x00mine\xfe"
        original = self.drive.write(base, theirs).entry

        def prepare() -> Change:
            change = self.writer.change("keep both", key="copy-sample")
            change.write(base, mine, on_conflict="copy")
            return change

        change = prepare()
        self.interrupt(change)

        copy, = (entry for entry in self.drive.list() if entry.copy_of)
        self.assertEqual(original.id, base.id)
        self.assertEqual(copy.copy_of, original.id)
        self.assertTrue(copy.id)
        self.assertNotEqual(copy.id, original.id)
        self.assertEqual(copy.rev, original.rev + 1)
        expected = Committed(copy.rev, (Written("copied", original, copy),))

        def check_files(current_copy: Entry) -> None:
            self.assertCountEqual(self.drive.list(), [original, current_copy])
            self.assertEqual(self.drive.read_bytes(original.path), theirs)
            self.assertEqual(self.drive.read_bytes(current_copy.path), mine)
            self.assertEqual(self.drive.info().seq, current_copy.rev)

        check_files(copy)

        # A fresh write can reuse an identical copy at its generated name.
        # Free that name so a second write would leave a visible duplicate.
        moved = self.drive.move(copy, "mine.bin").entry
        self.assertEqual((moved.id, moved.rev), (copy.id, copy.rev + 1))
        self.recover(change, expected)
        check_files(moved)

        # Rebuild the request so replay cannot use the Change's cached answer.
        self.assertEqual(prepare().commit(), expected)
        self.assertEqual(self.link.seen.count(self.request), 3)
        check_files(moved)
        self.assertEqual(
            [(event.seq, event.entry, event.message) for event in self.drive.changes(after=original.rev)],
            [(copy.rev, copy, "keep both"), (moved.rev, moved, "")],
        )

    def test_folder_creation_with_a_new_child(self) -> None:
        change = self.writer.change("create inbox", key="create-inbox")
        change.mkdir("inbox")
        self.interrupt(change)

        # Observe the folder before the other client can create it implicitly.
        folder = self.drive.stat("inbox")
        self.assertTrue(folder.id)
        self.assertEqual((folder.kind, folder.rev), ("folder", 1))
        expected = Committed(folder.rev, (Written("applied", folder),))
        data = b"\x00delivery\r\n\xff"
        child = self.drive.write("inbox/item.bin", data, message="deliver item").entry
        self.assertEqual((child.parent, child.rev), (folder.id, folder.rev + 1))

        # A fresh mkdir here would report "unchanged" at the child's sequence.
        self.recover(change, expected)
        self.assertEqual(self.drive.info().seq, child.rev)
        self.assertEqual(list(self.drive.list(recursive=True)), [folder, child])
        self.assertEqual(self.drive.read_bytes("inbox/item.bin"), data)
        self.assertEqual(
            [(e.seq, e.kind, e.entry, e.message) for e in self.drive.changes()],
            [(folder.rev, "mkdir", folder, "create inbox"), (child.rev, "put", child, "deliver item")],
        )

    def test_move_after_source_name_reused(self) -> None:
        first, second = b"\x00original\xff", b"\x00replacement\xfe"
        original = self.drive.write("active.bin", first).entry
        change = self.writer.change("archive sample", key="archive-sample")
        change.move(original.path, "archive.bin")
        self.interrupt(change)

        moved = self.drive.stat("archive.bin")
        self.assertTrue(original.id)
        self.assertEqual((moved.id, moved.rev), (original.id, original.rev + 1))
        self.assertEqual(list(self.drive.list()), [moved])
        self.assertEqual(self.drive.read_bytes(moved.path), first)
        expected = Committed(moved.rev, (Written("applied", moved),))

        # Looking up the source again would now select a different file.
        replacement = self.drive.write(original.path, second, message="new sample").entry
        self.assertTrue(replacement.id)
        self.assertNotEqual(replacement.id, original.id)
        self.assertEqual(replacement.rev, moved.rev + 1)
        self.recover(change, expected)
        self.assertCountEqual(self.drive.list(), [moved, replacement])
        self.assertEqual(self.drive.read_bytes("archive.bin"), first)
        self.assertEqual(self.drive.read_bytes(original.path), second)
        self.assertEqual(self.drive.info().seq, replacement.rev)
        self.assertEqual(
            [(e.seq, e.kind, e.from_path, e.entry, e.message) for e in self.drive.changes(after=original.rev)],
            [
                (moved.rev, "move", original.path, moved, "archive sample"),
                (replacement.rev, "put", "", replacement, "new sample"),
            ],
        )

    def test_trash_after_name_reused(self) -> None:
        old, new = b"\x00original\xff", b"\x00replacement\xfe"
        original = self.drive.write("sample.bin", old).entry
        change = self.writer.change("trash original", key="trash-sample")
        change.delete(original)
        self.interrupt(change)

        self.assertEqual(list(self.drive.list()), [])
        tombstone, = self.drive.list(deleted=True)
        self.assertTrue(tombstone.deleted)
        self.assertEqual((tombstone.id, tombstone.path), (original.id, original.path))
        self.assertEqual(tombstone.rev, original.rev + 1)
        expected = Committed(tombstone.rev, (Written("applied", tombstone),))

        replacement = self.drive.write(original.path, new, message="reuse path").entry
        self.assertNotEqual(replacement.id, original.id)
        self.assertEqual(replacement.rev, tombstone.rev + 1)
        receipt = self.recover(change, expected)
        self.assertEqual(self.drive.info().seq, replacement.rev)
        self.assertEqual(list(self.drive.list()), [replacement])
        self.assertEqual(list(self.drive.list(deleted=True)), [tombstone])
        self.assertEqual(self.drive.read_bytes(receipt.results[0].entry, rev=original.rev), old)
        self.assertEqual(self.drive.read_bytes(original.path), new)
        self.assertEqual(
            [(e.seq, e.kind, e.entry, e.message) for e in self.drive.changes(after=original.rev)],
            [
                (tombstone.rev, "delete", tombstone, "trash original"),
                (replacement.rev, "put", replacement, "reuse path"),
            ],
        )

    def test_restore_the_selected_deleted_id(self) -> None:
        old, new = b"\x00original\xff", b"\x00replacement\xfe"
        first = self.drive.write("sample.bin", old).entry
        deleted = self.drive.delete(first).entry
        # Neither the newest deletion nor the live file is the one to restore.
        middle = self.drive.write(first.path, b"intermediate").entry
        skipped = self.drive.delete(middle).entry
        current = self.drive.write(first.path, new).entry
        self.assertEqual(len({first.id, middle.id, current.id}), 3)

        change = self.writer.change("recover original", key="restore-original")
        change.restore(first.path, id=first.id, to="recovered.bin")
        self.interrupt(change)

        restored = self.drive.stat("recovered.bin")
        self.assertEqual((restored.id, restored.rev), (first.id, current.rev + 1))
        expected = Committed(restored.rev, (Written("applied", restored),))

        def check_files() -> None:
            self.assertEqual(self.drive.info().seq, restored.rev)
            self.assertCountEqual(self.drive.list(), [current, restored])
            self.assertEqual(list(self.drive.list(deleted=True)), [skipped])
            self.assertEqual(self.drive.read_bytes(first.path), new)
            self.assertEqual(self.drive.read_bytes(restored.path), old)

        check_files()
        self.recover(change, expected)
        check_files()
        self.assertEqual(
            [(e.seq, e.kind, e.prev_rev, e.entry, e.message) for e in self.drive.changes(after=current.rev)],
            [(restored.rev, "restore", deleted.rev, restored, "recover original")],
        )


class InterruptedReplies(Case):
    def test_append_recovers_the_exact_batch_once(self) -> None:
        seed = self.drive.write("rows.csv", b"id,status\r\n", exec=True).entry
        expected = b"id,status\r\n1,caf\xc3\xa9\r\n2,done\n"
        proxy = self.proxy()
        writer = self.connect(proxy.url, session="import-7", patience=0)
        request = ("POST", f"/v1/drives/{writer.id}/commits")
        observed: list[tuple[Entry, Entry]] = []

        def lose_first_reply(method: str, path: str) -> str | None:
            if (method, path) == request:
                if proxy.seen.count(request) == 1:
                    return "drop"
                # Another batch arrives after the first response was lost but before
                # replay. A new append would now duplicate our rows at the end.
                saved = self.drive.stat(seed.path)
                later = self.drive.append(saved, "3,other", message="batch 8").entry
                observed.append((saved, later))
            return None

        proxy.fault = lose_first_reply
        receipt = writer.append(seed, "1,caf\u00e9\r\n2,done", message="batch 7")
        self.assertEqual(proxy.seen.count(request), 2)
        (saved, later), = observed
        self.assertEqual(receipt, Written("applied", saved))
        self.assertEqual((saved.id, saved.rev, saved.size), (seed.id, seed.rev + 1, len(expected)))
        self.assertTrue(saved.exec)
        self.assertEqual((later.id, later.rev), (seed.id, saved.rev + 1))
        self.assertEqual(self.drive.stat(seed.path), later)
        self.assertEqual(self.drive.read_bytes(receipt.entry), expected)
        self.assertEqual(self.drive.read_bytes(seed.path), expected + b"3,other\n")
        self.assertEqual(self.drive.info().seq, later.rev)
        first, second = self.drive.changes(after=seed.rev)
        self.assertEqual((first.seq, first.prev_rev, first.entry), (saved.rev, seed.rev, saved))
        self.assertEqual((first.entry.actor.session, first.message), ("import-7", "batch 7"))
        self.assertEqual((second.seq, second.prev_rev, second.entry), (later.rev, saved.rev, later))
        self.assertEqual(second.message, "batch 8")

    def test_approval_without_repeating_the_decision(self) -> None:
        original = self.drive.write("AGENTS.md", b"Run one test.\r\n").entry
        token = self.account.create_token("editor", self.name, kind="sandbox", write=True, ttl=timedelta(hours=1))
        proxy = self.proxy()
        owner = self.connect(proxy.url)  # Keep normal retry patience for the decision.
        editor = self.connect(proxy.url, token=token.secret)
        message = "expand test coverage"
        change = editor.change(message, key="expand-tests")
        change.edit(original, "one test", "all tests")
        with self.assertRaises(Held) as held:
            change.commit()
        self.assertIsNone(change.result)
        request = held.exception.hold
        self.assertEqual([(h.id, h.commits) for h in owner.holds()], [(request, 1)])
        shown = owner.held(request)
        self.assertTrue(shown.mark)
        self.assertEqual(shown.would, HoldResult(applied=1, stale=0, files=0))
        self.assertEqual(self.drive.read_bytes(original.path), b"Run one test.\r\n")

        decision = ("POST", f"/v1/drives/{owner.id}/holds/{request}")
        submit = ("POST", f"/v1/drives/{editor.id}/commits")
        proxy.fault = lambda method, path: "drop" if (method, path) == decision else None
        with self.assertRaises(Unavailable) as lost:
            owner.settle(request, approve=True, mark=shown.mark)
        self.assertIn("may or may not be saved", lost.exception.message)
        self.assertEqual(proxy.seen.count(decision), 1)
        self.assertEqual(proxy.seen.count(submit), 1)

        # A missing hold alone could also mean refusal. Observe the edit before replay.
        self.assertEqual(owner.holds(), [])
        saved = self.drive.stat(original.path)
        self.assertEqual((saved.id, saved.rev), (original.id, original.rev + 1))
        self.assertEqual(saved.actor.label, "editor")
        self.assertEqual(self.drive.read_bytes(saved), b"Run all tests.\r\n")
        receipt = change.commit()
        self.assertEqual(receipt, Committed(saved.rev, (Written("applied", saved),)))
        self.assertEqual(change.commit(), receipt)
        self.assertEqual(proxy.seen.count(submit), 2)
        self.assertEqual(proxy.seen.count(decision), 1)

        self.assertEqual(owner.holds(), [])
        self.assertEqual(self.drive.info().seq, saved.rev)
        self.assertEqual(self.drive.read_bytes(original.path), b"Run all tests.\r\n")
        self.assertEqual(
            [(e.seq, e.kind, e.prev_rev, e.entry, e.message) for e in self.drive.changes(after=original.rev)],
            [(saved.rev, "put", original.rev, saved, message)],
        )

    def test_history_retries_only_the_interrupted_page(self) -> None:
        old, boundary = b"\x00oldest\xff", b"\x00end of page one\r\n"
        sentinel = self.drive.write("old.bin", old, message="oldest").entry
        # History returns steps within a commit in reverse order.
        change = self.drive.change("newer")
        change.write("new-0000.bin", boundary)
        for i in range(1, 1000):
            change.write(f"new-{i:04}.bin", b"")
        batch = change.commit()

        proxy = self.proxy()
        reader = self.connect(proxy.url, patience=5)
        proxy.seen.clear()
        path = f"/v1/drives/{reader.id}/history"
        first = ("GET", path)
        continuation = ("GET", f"{path}?before={batch.seq}")

        def drop_once(method: str, target: str) -> str | None:
            if (method, target) == continuation and proxy.seen.count(continuation) == 1:
                return "drop"
            return None

        proxy.fault = drop_once
        history = reader.history()
        events = list(islice(history, 1000))
        self.assertEqual(proxy.seen, [first])
        # A newer commit must not cause the reader to restart at the head.
        marker = self.drive.write("arrived.txt", b"later").entry
        events.append(next(history))
        with self.assertRaises(StopIteration):
            next(history)
        self.assertEqual(proxy.seen, [first, continuation, continuation])

        self.assertEqual(len({event.entry.id for event in events}), 1001)
        expected = [result.entry for result in reversed(batch.results)] + [sentinel]
        self.assertEqual([event.entry for event in events], expected)
        live = list(self.drive.changes())
        self.assertEqual(live[-1].entry, marker)
        self.assertEqual(events[::-1], live[:-1])
        self.assertEqual(self.drive.read_bytes(events[-2].entry), boundary)
        self.assertEqual(self.drive.read_bytes(events[-1].entry), old)


class WatchRestart(unittest.TestCase):
    def test_watch_after_server_restart(self) -> None:
        server = Server()
        self.addCleanup(server.remove)
        account = connect_account(server.url, server.token, patience=2, timeout=5)
        self.addCleanup(account.close)
        start = account.create_drive("watch")
        drive = account.open(start.id)

        def receive(watch: Watcher) -> Commit:
            commit = pool.submit(next, watch).result(timeout=10)
            self.assertEqual(watch.seq, commit.seq)
            return commit

        # Close the watch before joining the worker, even if next() times out.
        with ThreadPoolExecutor(1) as pool, drive.watch() as watch:
            self.assertEqual(watch.seq, start.seq)
            original = drive.write("report.bin", b"first", message="seed").entry
            first = receive(watch)
            self.assertEqual(first.seq, start.seq + 1)
            self.assertEqual([event.entry for event in first.events], [original])
            checkpoint = drive.info()
            self.assertTrue(checkpoint.epoch)
            self.assertEqual((checkpoint.epoch, checkpoint.seq), (start.epoch, watch.seq))

            # The first yield left the event stream open. Keep this iterator
            # paused until two more commits are ready on the restarted server.
            server.stop()
            server.start()
            resumed = drive.info()
            self.assertEqual((resumed.id, resumed.epoch, resumed.seq), (start.id, checkpoint.epoch, watch.seq))
            batch = drive.change("publish")
            batch.write(original, b"\x00updated\xff")
            batch.write("index.txt", b"report.bin\n")
            published = batch.commit()
            report, index = (result.entry for result in published.results)
            later = drive.write(index, b"verified\n", message="verify").entry
            self.assertEqual((published.seq, later.rev), (checkpoint.seq + 1, checkpoint.seq + 2))
            self.assertEqual(watch.seq, checkpoint.seq)
            second = receive(watch)
            self.assertEqual(second.seq, published.seq)
            third = receive(watch)
            self.assertEqual(third.seq, later.rev)

            # A fresh notification must follow the backlog without a replay.
            marker = drive.write("done", b"ok", message="finish").entry
            fourth = receive(watch)
            self.assertEqual(fourth.seq, later.rev + 1)

        self.assertEqual(list(watch), [])
        self.assertTrue(original.id)
        self.assertTrue(index.id)
        self.assertTrue(marker.id)
        self.assertEqual(len({original.id, index.id, marker.id}), 3)
        self.assertEqual((report.id, later.id), (original.id, index.id))
        self.assertEqual(drive.read_bytes(original), b"first")
        self.assertEqual(drive.read_bytes(report.path), b"\x00updated\xff")
        self.assertEqual(drive.read_bytes(index), b"report.bin\n")
        self.assertEqual(drive.read_bytes(index.path), b"verified\n")
        self.assertEqual(drive.read_bytes(marker.path), b"ok")
        events = tuple(drive.changes(after=start.seq))
        self.assertEqual(
            [(e.seq, e.kind, e.entry, e.message) for e in events],
            [
                (original.rev, "put", original, "seed"),
                (published.seq, "put", report, "publish"),
                (published.seq, "put", index, "publish"),
                (later.rev, "put", later, "verify"),
                (marker.rev, "put", marker, "finish"),
            ],
        )
        self.assertEqual(
            [first, second, third, fourth],
            [
                Commit(original.rev, events[:1]),
                Commit(published.seq, events[1:3]),
                Commit(later.rev, events[3:4]),
                Commit(marker.rev, events[4:]),
            ],
        )
        final = drive.info()
        self.assertEqual((final.epoch, final.seq), (checkpoint.epoch, watch.seq))

        # A restarted client can also resume from the saved epoch and sequence.
        fresh = account.open(start.id)
        self.assertEqual(fresh.info().epoch, checkpoint.epoch)
        with ThreadPoolExecutor(1) as pool, fresh.watch(after=checkpoint.seq) as reopened:
            self.assertEqual([receive(reopened) for _ in range(3)], [second, third, fourth])
        self.assertEqual(list(reopened), [])
