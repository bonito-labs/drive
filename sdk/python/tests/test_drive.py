import dataclasses
import io
import os
import threading
import unittest
from datetime import datetime, timedelta

import support
from support import QUICK, Case

import bonito_drive
from bonito_drive import (
    BadName, DriveReset, EditAmbiguous, EditNotFound, Exists, Forbidden, Held, Internal, Invalid, NotFound, Stale,
    Unauthorized, Unavailable,
)

ODD = "a dir/b #1?%20 ü 日本.txt"


class Files(Case):
    def test_write_read_list_move_delete_restore(self) -> None:
        first = self.drive.write("notes/a.md", "one\n", message="start").entry
        self.assertEqual((first.path, first.size, first.kind), ("notes/a.md", 4, "file"))
        self.assertIsNotNone(first.mod_time.tzinfo)
        self.assertEqual(self.drive.read_text("notes/a.md"), "one\n")
        second = self.drive.write("notes/a.md", b"two\n", base=first.rev).entry
        self.assertEqual(second.id, first.id)
        self.assertEqual(self.drive.read_text("notes/a.md", rev=first.rev), "one\n")
        self.assertEqual(self.drive.read_bytes(first), b"one\n")
        self.assertEqual(self.drive.write("notes/a.md", "two\n", base=second.rev).outcome, "unchanged")

        self.drive.mkdir("empty")
        self.assertEqual([e.path for e in self.drive.list()], ["empty", "notes"])
        self.assertEqual([e.path for e in self.drive.list(recursive=True, glob="*.md")], ["notes/a.md"])
        self.assertEqual([e.path for e in self.drive.list("notes")], ["notes/a.md"])
        self.assertEqual(self.drive.list(as_of=first.rev, recursive=True).__next__().path, "notes")

        moved = self.drive.move("notes/a.md", "b.md").entry
        self.assertEqual((moved.id, moved.path), (first.id, "b.md"))
        self.drive.delete("b.md")
        with self.assertRaises(NotFound):
            self.drive.stat("b.md")
        self.assertEqual([e.path for e in self.drive.list(deleted=True)], ["b.md"])
        back = self.drive.restore("b.md").entry
        self.assertEqual(self.drive.read_text("b.md"), "two\n")
        self.drive.restore(back, rev=first.rev)
        self.assertEqual(self.drive.read_text("b.md"), "one\n")
        with self.assertRaises(NotFound):
            self.drive.restore("never was")

        kinds = [e.kind for e in self.drive.history("b.md")]
        self.assertEqual(kinds[:3], ["restore", "restore", "delete"])
        events = list(self.drive.changes())
        self.assertEqual(events[0].seq, 1)
        self.assertEqual([e.message for e in events if e.seq == 1], ["start", "start"])
        self.assertEqual([e.from_path for e in events if e.kind == "move"], ["notes/a.md"])
        self.assertEqual(self.drive.info().seq, events[-1].seq)

    def test_search(self) -> None:
        self.drive.write("s/plan.md", "# Plan\nThe launch waits for the billing review.\n")
        self.drive.write("s/bill.md", "billing\n")
        found = self.drive.search("launch billing", folder="s")
        self.assertEqual([h.path for h in found.hits], ["s/plan.md", "s/bill.md"])
        self.assertEqual((found.total, found.complete, found.more, found.unread), (2, True, False, 0))
        line = found.hits[0].lines[0]
        self.assertEqual((line.line, line.text, line.place), (2, "The launch waits for the billing review.", ""))
        self.assertEqual(self.drive.search("absentword").hits, ())
        with self.assertRaises(Invalid):
            self.drive.search("?")

    def test_odd_names(self) -> None:
        entry = self.drive.write(ODD, "here\nneedle\n").entry
        self.assertEqual(entry.path, ODD)
        self.assertEqual(self.drive.stat(ODD).id, entry.id)
        self.assertEqual(self.drive.read_text(ODD), "here\nneedle\n")
        self.assertEqual([e.path for e in self.drive.list("a dir")], [ODD])
        self.assertEqual(next(self.drive.history(ODD)).entry.path, ODD)
        match = next(self.drive.grep("NEEDLE", ignore_case=True, context=1))
        self.assertEqual((match.path, match.line, match.text, match.before), (ODD, 2, "needle", ("here",)))
        self.assertEqual(list(self.drive.grep("n.edle", literal=True)), [])
        self.drive.write("image", b"\0needle")
        found = self.drive.grep("needle")
        self.assertEqual(([m.path for m in found], found.skipped), ([ODD], 1))
        self.drive.edit(ODD, "needle", "pin")
        local = os.path.join(self.folder(), "x")
        self.drive.download(ODD, local)
        with open(local, "rb") as f:
            self.assertEqual(f.read(), b"here\npin\n")
        self.drive.move(ODD, "c & d=#.txt")
        self.drive.delete("c & d=#.txt")
        self.drive.restore("c & d=#.txt")

    def test_pages(self) -> None:
        with self.drive.change() as change:
            for i in range(1000):
                change.write(f"f/{i:04}", "")
        with self.drive.change() as change:
            for i in range(5):
                change.write(f"g/{i}", "")
        self.assertEqual(sum(1 for _ in self.drive.list(recursive=True)), 1007)
        self.assertEqual(sum(1 for _ in self.drive.changes()), 1007)
        self.assertEqual(sum(1 for _ in self.drive.history()), 1007)


class Conflicts(Case):
    def two(self) -> tuple[bonito_drive.Entry, bonito_drive.Entry]:
        base = self.drive.write("a.txt", "one\ntwo\nthree\nfour\nfive\n").entry
        theirs = self.drive.write("a.txt", "ONE\ntwo\nthree\nfour\nfive\n", base=base.rev).entry
        return base, theirs

    def test_refuse(self) -> None:
        base, theirs = self.two()
        with self.assertRaises(Stale) as caught:
            self.drive.write("a.txt", "mine", base=base.rev)
        assert caught.exception.current is not None
        self.assertEqual((caught.exception.current.rev, caught.exception.code), (theirs.rev, "stale"))
        with self.assertRaises(Exists):
            self.drive.write("a.txt", "mine")
        with self.assertRaises(Exists):
            self.drive.write("a.txt", "mine", on_conflict="merge")
        self.assertEqual(self.drive.stat("a.txt").rev, theirs.rev)

    def test_merge(self) -> None:
        base, _ = self.two()
        done = self.drive.write("a.txt", "one\ntwo\nthree\nfour\nFIVE\n", base=base.rev, on_conflict="merge")
        self.assertEqual(done.outcome, "merged")
        self.assertEqual(self.drive.read_text("a.txt"), "ONE\ntwo\nthree\nfour\nFIVE\n")
        with self.assertRaises(Stale):
            self.drive.write("a.txt", "uno\ntwo\nthree\nfour\nfive\n", base=base.rev, on_conflict="merge")

    def test_copy(self) -> None:
        base, theirs = self.two()
        done = self.drive.write("a.txt", "uno\n", base=base.rev, on_conflict="copy")
        assert done.copy is not None
        self.assertEqual((done.outcome, done.entry.rev, done.copy.copy_of), ("copied", theirs.rev, theirs.id))
        self.assertEqual(self.drive.read_text(done.copy), "uno\n")
        again = self.drive.write("a.txt", "other", on_conflict="copy")
        self.assertEqual(again.outcome, "copied")
        self.assertEqual(self.drive.read_text("a.txt"), "ONE\ntwo\nthree\nfour\nfive\n")

    def test_replacing_keeps_the_exec_bit(self) -> None:
        first = self.drive.write("run.sh", "a", exec=True).entry
        second = self.drive.write("run.sh", "b", base=first.rev).entry
        self.assertTrue(second.exec)
        self.drive.edit("run.sh", "b", "c")
        self.assertTrue(self.drive.stat("run.sh").exec)


class Edits(Case):
    def test_exact_text(self) -> None:
        self.drive.write("a", "x = 1\r\ny = 1\r\n")
        with self.assertRaises(EditAmbiguous) as twice:
            self.drive.edit("a", "= 1", "= 2")
        self.assertIn("2 times (lines 1, 2)", twice.exception.message)
        with self.assertRaises(EditNotFound) as none:
            self.drive.edit("a", "x  =  1", "")
        self.assertIn("spaces or line endings, at line 1", none.exception.message)
        with self.assertRaises(Invalid):
            self.drive.edit("a", "x", "x")
        self.drive.edit("a", "1\ny", "3\ny")
        self.drive.edit("a", " = ", ": ", all=True)
        self.assertEqual(self.drive.read_bytes("a"), b"x: 3\r\ny: 1\r\n")
        self.drive.write("bin", b"\xff")
        with self.assertRaises(Invalid):
            self.drive.edit("bin", "a", "b")
        with self.assertRaises(NotFound):
            self.drive.edit("gone", "a", "b")

    def test_eight_writers_lose_nothing(self) -> None:
        each = 2 if QUICK else 6
        self.drive.write("log", "END\n")
        failed: list[BaseException] = []

        def work(who: int) -> None:
            try:
                for n in range(each):
                    self.drive.edit("log", "END\n", f"{who}.{n}\nEND\n")
            except BaseException as error:
                failed.append(error)

        threads = [threading.Thread(target=work, args=(i,)) for i in range(8)]
        for t in threads:
            t.start()
        for t in threads:
            t.join()
        self.assertEqual(failed, [])
        lines = self.drive.read_text("log").split()
        self.assertEqual(sorted(lines), sorted([f"{w}.{n}" for w in range(8) for n in range(each)] + ["END"]))


class Changes(Case):
    def test_atomic(self) -> None:
        a = self.drive.write("a", "a").entry
        seq = self.drive.info().seq
        with self.assertRaises(RuntimeError):
            with self.drive.change() as change:
                change.write("b", "b")
                raise RuntimeError
        with self.assertRaises(Stale):
            with self.drive.change() as change:
                change.write("b", "b")
                change.write("a", "new", base=a.rev - 1 or 99)
        self.assertEqual(self.drive.info().seq, seq)
        self.assertEqual([e.path for e in self.drive.list()], ["a"])
        with self.drive.change("why") as change:
            change.write("b", "one two")
            change.edit("b", "two", "2")
            change.move("a", "c")
            change.edit("c", "a", "A")
            change.mkdir("d")
        assert change.result is not None
        self.assertEqual(change.result.seq, seq + 1)
        self.assertEqual((self.drive.read_text("b"), self.drive.read_text("c")), ("one 2", "A"))
        self.assertIs(change.commit(), change.result)
        with self.assertRaises(Invalid):
            change.delete("b")
        with self.drive.change() as nothing:
            pass
        self.assertIsNone(nothing.result)

    def test_an_edit_in_a_change_does_not_overwrite(self) -> None:
        self.drive.write("a", "x y")
        with self.assertRaises(Stale):
            with self.drive.change() as change:
                change.edit("a", "x", "1")
                self.drive.edit("a", "y", "2")
        self.assertEqual(self.drive.read_text("a"), "x 2")

    def test_delete_folder_sees_later_changes(self) -> None:
        self.drive.write("d/a", "a")
        change = self.drive.change()
        change.delete("d")
        self.drive.write("d/b", "b")
        with self.assertRaises(Stale):
            change.commit()
        self.drive.delete("d")
        self.assertEqual(list(self.drive.list()), [])


class LostReplies(Case):
    def once(self, fault: str) -> None:
        proxy = self.proxy()
        drive = self.connect(proxy.url)
        faults = [fault]
        proxy.fault = lambda m, p: faults.pop() if p.endswith("/commits") and faults else None
        done = drive.write("a", "once")
        self.assertEqual((done.outcome, faults), ("applied", []))
        self.assertEqual(sum(1 for m, p in proxy.seen if p.endswith("/commits")), 2)
        self.assertEqual(len(list(self.drive.history())), 1)

    def test_cut_after_it_was_applied(self) -> None:
        self.once("drop")

    def test_unavailable_after_it_was_applied(self) -> None:
        self.once("503")

    def test_asking_again_after_giving_up(self) -> None:
        proxy = self.proxy()
        drive = self.connect(proxy.url, patience=0)
        proxy.fault = lambda m, p: "drop" if p.endswith("/commits") else None
        change = drive.change()
        change.write("a", "once")
        with self.assertRaises(Unavailable) as caught:
            change.commit()
        self.assertIn("may or may not be saved", caught.exception.message)
        proxy.fault = lambda m, p: None
        self.assertEqual(change.commit().results[0].outcome, "applied")
        self.assertEqual(len(list(self.drive.history())), 1)


class Blocks(Case):
    def big(self) -> tuple[str, bytes]:
        data = os.urandom(20 << 20)
        path = os.path.join(self.folder(), "big")
        with open(path, "wb") as f:
            f.write(data)
        return path, data

    def test_upload_resumes_and_reads_ranges(self) -> None:
        local, data = self.big()
        proxy = self.proxy()
        drive = self.connect(proxy.url, patience=0)
        puts: list[str] = []

        def fail_after_two(method: str, path: str) -> str | None:
            if method != "PUT":
                return None
            puts.append(path)
            return "refuse" if len(puts) > 2 else None

        proxy.fault = fail_after_two
        with self.assertRaises(Unavailable):
            drive.upload(local, "big")
        proxy.fault = lambda m, p: None
        proxy.seen.clear()
        entry = drive.upload(local, "big").entry
        self.assertEqual(entry.size, len(data))
        self.assertEqual(sum(1 for m, _ in proxy.seen if m == "PUT"), 3)

        edge = 4 << 20
        proxy.seen.clear()
        self.assertEqual(drive.read_bytes("big", start=edge - 3, length=6), data[edge - 3 : edge + 3])
        self.assertTrue(all("length=3" in p for _, p in proxy.seen if "/blocks/" in p))
        self.assertEqual(drive.read_bytes("big", start=len(data) - 2, length=100), data[-2:])
        with drive.open("big") as ranged:
            self.assertEqual(ranged.seek(-5, io.SEEK_END), len(data) - 5)
            self.assertEqual(ranged.read(), data[-5:])
            ranged.seek(edge - 10)
            self.assertEqual(ranged.read(20), data[edge - 10 : edge + 10])
            self.assertEqual(ranged.entry.size, len(data))
            ranged.seek(0)
            self.assertEqual(ranged.read(), data)
        target = os.path.join(self.folder(), "out")
        drive.download("big", target)
        with open(target, "rb") as f:
            self.assertEqual(f.read(), data)

    def test_bytes_larger_than_inline(self) -> None:
        data = os.urandom(70_000)
        self.drive.write("a", data)
        self.assertEqual(self.drive.read_bytes("a"), data)

    def test_damage_is_noticed(self) -> None:
        data = os.urandom(200_000)
        self.drive.write("a", data)
        proxy = self.proxy()
        drive = self.connect(proxy.url)
        proxy.fault = lambda m, p: "damage" if "/blocks/" in p and "offset=0&" in p else None
        folder = self.folder()
        target = os.path.join(folder, "out")
        with open(target, "wb") as f:
            f.write(b"before")
        with self.assertRaises(Internal):
            drive.read_bytes("a")
        with self.assertRaises(Internal):
            drive.download("a", target)
        with self.assertRaises(Internal):
            with drive.open("a") as reader:
                while reader.read(1000):
                    pass
        self.assertEqual(os.listdir(folder), ["out"])
        with open(target, "rb") as f:
            self.assertEqual(f.read(), b"before")


class Watching(Case):
    def follow(self, watcher: bonito_drive.Watcher) -> tuple[list[bonito_drive.Commit], threading.Semaphore, threading.Thread]:
        got: list[bonito_drive.Commit] = []
        arrived = threading.Semaphore(0)

        def run() -> None:
            for commit in watcher:
                got.append(commit)
                arrived.release()

        thread = threading.Thread(target=run, daemon=True)
        thread.start()
        self.addCleanup(thread.join, 5)
        self.addCleanup(watcher.close)
        return got, arrived, thread

    def test_commits_and_close(self) -> None:
        self.drive.write("old", "")
        got, arrived, thread = self.follow(self.drive.watch())
        with self.drive.change("two") as change:
            change.write("a", "")
            change.write("b", "")
        self.assertTrue(arrived.acquire(timeout=10))
        self.assertEqual([e.entry.path for e in got[0].events], ["a", "b"])
        with self.drive.watch(0) as earlier:
            self.assertEqual([next(earlier).seq, next(earlier).seq], [1, 2])
        with self.assertRaises(DriveReset):
            next(self.drive.watch(1000))

    def test_close_from_another_thread(self) -> None:
        watcher = self.drive.watch()
        _, _, thread = self.follow(watcher)
        threading.Event().wait(0.3)
        watcher.close()
        thread.join(5)
        self.assertFalse(thread.is_alive())

    def test_across_a_restart(self) -> None:
        server = support.Server()
        self.addCleanup(server.remove)
        account = bonito_drive.connect_account(server.url, server.token, patience=0)
        self.addCleanup(account.close)
        account.create_drive("w")
        drive = account.open("w")
        got, arrived, _ = self.follow(drive.watch())
        drive.write("a", "")
        self.assertTrue(arrived.acquire(timeout=10))
        server.stop()
        threading.Event().wait(0.5)
        server.start()
        drive.write("b", "")
        self.assertTrue(arrived.acquire(timeout=20))
        self.assertEqual([c.seq for c in got], [1, 2])

    @unittest.skipIf(QUICK, "waits for a heartbeat")
    def test_an_idle_stream_stays(self) -> None:
        silence = bonito_drive._drive.SILENCE
        bonito_drive._drive.SILENCE = 20
        self.addCleanup(setattr, bonito_drive._drive, "SILENCE", silence)
        proxy_free = self.drive.watch()
        opened: list[int] = []
        events = proxy_free._events

        def counted():  # type: ignore[no-untyped-def]
            opened.append(1)
            return events()

        proxy_free._events = counted  # type: ignore[method-assign]
        _, arrived, _ = self.follow(proxy_free)
        threading.Event().wait(23)
        self.drive.write("late", "")
        self.assertTrue(arrived.acquire(timeout=10))
        self.assertEqual(len(opened), 1)


class Access(Case):
    def test_agent_deletes_are_held(self) -> None:
        with self.drive.change() as change:
            for i in range(30):
                change.write(f"d/{i}", "")
        token = self.account.create_token("robot", self.name, write=True)
        agent = self.connect(token=token.secret, session="run 7 ü")
        change = agent.change("clear out")
        change.delete("d")
        with self.assertRaises(Held) as first:
            change.commit()
        with self.assertRaises(Held) as second:
            change.commit()
        self.assertEqual(first.exception.hold, second.exception.hold)
        self.assertEqual(sum(1 for _ in self.drive.list("d")), 30)
        hold = self.drive.holds()[0]
        self.assertEqual((hold.id, hold.files, hold.actor.label), (first.exception.hold, 30, "robot"))
        with self.assertRaises(Forbidden):
            agent.settle(hold.id, approve=True)
        with self.assertRaises(Invalid):
            self.drive.settle(hold.id, approve=True)
        shown = self.drive.held(hold.id)
        self.assertEqual((shown.hold.files, shown.commits[0].message, len(shown.commits[0].ops)), (30, "clear out", 1))
        self.assertEqual((len(shown.goes), agent.held(hold.id).mark), (30, ""))
        self.assertEqual(self.drive.settle(hold.id, approve=True, mark=shown.mark).files, 30)
        self.assertEqual(change.commit().results[0].outcome, "applied")
        self.assertEqual(list(self.drive.list()), [])
        agent.write("mine", "")
        self.assertEqual(self.drive.stat("mine").actor.session, "run 7 ü")
        self.assertEqual(next(self.drive.history(session="run 7 ü")).entry.path, "mine")

    def test_one_folder_and_read_only(self) -> None:
        self.drive.write("in/a", "needle")
        self.drive.write("out/b", "needle")
        made = self.account.create_token("limited", self.name, folder="in", ttl=timedelta(hours=1))
        self.assertNotIn(made.secret, repr(made))
        assert made.info.expires is not None
        self.assertGreater(made.info.expires, datetime.now(made.info.expires.tzinfo))
        limited = self.connect(token=made.secret)
        self.assertEqual(limited.info().prefix, "in")
        self.assertEqual(limited.read_text("in/a"), "needle")
        self.assertEqual([m.path for m in limited.grep("needle")], ["in/a"])
        with self.assertRaises(NotFound):
            limited.read_text("out/b")
        with self.assertRaises(Forbidden):
            limited.write("in/c", "")
        watcher = limited.watch()
        self.drive.write("out/c", "")
        self.drive.write("in/d", "")
        self.assertEqual([e.entry.path for e in next(watcher).events], ["in/d"])
        watcher.close()
        self.assertEqual(list(watcher), [])
        writer = self.account.create_token("writer", self.name, folder="in", write=True, kind="sandbox", ttl=timedelta(hours=1))
        with self.assertRaises(Forbidden):
            self.connect(token=writer.secret).write("out/c", "")

        me = self.account.me()
        self.assertEqual(me.token.kind, "device")
        self.assertIn(made.info.id, [t.id for t in self.account.tokens()])
        self.account.revoke_token(made.info.id)
        with self.assertRaises(Unauthorized):
            limited.info()


if __name__ == "__main__":
    unittest.main()
