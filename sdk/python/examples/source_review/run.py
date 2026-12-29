"""Run source reviews against a disposable Bonito server."""

from __future__ import annotations

import argparse
import json
from pathlib import Path
import sys
import unittest

HERE = Path(__file__).resolve().parent
sys.path[:0] = [str(HERE), str(HERE.parents[1] / "tests")]

from checks import ReviewCase
from bonito_drive import Drive, Entry, Held, HoldResult, Unavailable


class SourceReview(ReviewCase):
    def test_summary(self) -> None:
        """Refresh a shipment total after one warehouse corrects its count."""
        d = self.drive
        east = d.write("east.txt", "18\n").entry
        west = d.write("west.txt", "12\n").entry

        def summarize(target: str | Entry, *counts: Entry) -> Entry:
            # Read and record the same revisions even if a warehouse edits its file.
            total = sum(int(d.read_text(count)) for count in counts)
            return self.review(target, f"Ship {total} boxes.\n", *counts)

        report = summarize("summary.md", east, west)
        self.check(report, (east, east, "current"), (west, west, "current"))

        corrected = d.write(west, "15\n").entry
        self.check(report, (east, east, "current"), (west, corrected, "changed"))
        if self.cli("cat", report.path) != "Ship 30 boxes.\n":
            raise AssertionError("The stale summary should still show the original total")

        refreshed = summarize(report, east, corrected)
        self.check(refreshed, (east, east, "current"), (corrected, corrected, "current"))
        if refreshed.id != report.id or refreshed.rev <= report.rev:
            raise AssertionError("Expected a new revision of the same summary")
        if self.cli("cat", refreshed.path) != "Ship 33 boxes.\n":
            raise AssertionError("The refreshed summary should include both warehouses")

    def test_rename(self) -> None:
        """A seating plan follows the original guest list when its old name is reused."""
        d = self.drive
        initial = "Guests: 24\n"
        guests = d.write("guests.txt", initial).entry

        def seating(entry: Entry) -> str:
            count = int(d.read_text(entry).split(": ")[1])
            return f"Reserve {count} seats.\n"

        plan = self.review("seating.md", seating(guests), guests)
        self.check(plan, (guests, guests, "current"))

        moved = d.move(guests, "friday.txt").entry
        self.check(plan, (guests, moved, "current"))

        # Both lists have identical text, so only the file ID distinguishes them.
        next_event = d.write(guests.path, initial).entry
        if moved.id != guests.id or next_event.id == guests.id:
            raise AssertionError("The original guest list should keep its ID after the move")
        self.check(plan, (guests, moved, "current"))

        # Editing by the original Entry follows the move even after the name is reused.
        updated = d.edit(guests, "24", "32").entry
        if updated.path != moved.path or d.read_text(next_event.path) != initial:
            raise AssertionError("Only Friday's guest list should have changed")
        self.check(plan, (guests, updated, "changed"))
        history = self.cli("history", "--inputs", plan.path)
        if moved.path not in history or next_event.path in history:
            raise AssertionError(f"Expected the review to point to Friday's list in {history!r}")

        refreshed = self.review(plan, seating(updated), updated)
        self.check(refreshed, (updated, updated, "current"))

        d.edit(next_event, "24", "18")
        self.check(refreshed, (updated, updated, "current"))

    def test_deleted_original(self) -> None:
        """A gate notice keeps its deleted source until a reviewer reads the new file."""
        d = self.drive
        assignment = "Gate 4\n"
        original = d.write("gate.txt", assignment).entry
        notice = self.review("boarding.md", f"Board at {d.read_text(original).strip()}.\n", original)
        self.check(notice, (original, original, "current"))

        d.delete(original)
        self.check(notice, (original, None, "gone"))

        replacement = d.write(original.path, assignment).entry
        if replacement.path != original.path or replacement.cid != original.cid:
            raise AssertionError("The replacement should have the same path and bytes")
        if replacement.id == original.id:
            raise AssertionError("Recreating the gate assignment should give it a new ID")
        self.check(notice, (original, None, "gone"))

        # Even an edit to the replacement leaves the original input marked gone.
        reassigned = d.edit(replacement, "4", "7").entry
        self.check(notice, (original, None, "gone"))

        refreshed = self.review(notice, f"Board at {d.read_text(reassigned).strip()}.\n", reassigned)
        self.check(refreshed, (reassigned, reassigned, "current"))
        latest = d.edit(reassigned, "7", "9").entry
        self.check(refreshed, (reassigned, latest, "changed"))

    def test_metadata(self) -> None:
        """A mode change preserves the review. Editing the source makes it stale."""
        def make_executable(drive: Drive, entry: Entry) -> Entry:
            updated = drive.write(entry, drive.read_bytes(entry), exec=True).entry
            if entry.exec or not updated.exec or updated.rev <= entry.rev:
                raise AssertionError(f"{entry.path} did not get a new executable revision")
            if updated.id != entry.id or updated.cid != entry.cid:
                raise AssertionError(f"Changing the mode altered {entry.path} or its contents")
            return updated

        d = self.drive
        source = d.write("backup.sh", "#!/bin/sh\nkeep_days=14\n").entry
        days = int(d.read_text(source).split("keep_days=")[1])
        report = self.review("review.md", f"Backups are kept for {days} days.\n", source)
        self.check(report, (source, source, "current"))

        executable = make_executable(d, source)
        self.check(report, (source, executable, "current"))

        # The original report writer still owns the recorded read.
        marked = make_executable(d, report)
        self.check(marked, (source, executable, "current"), writer=report)

        edited = d.edit(executable, "keep_days=14", "keep_days=30").entry
        self.check(marked, (source, edited, "changed"), writer=report)

    def test_restore(self) -> None:
        """Restore the earlier of two identical reports with different executable bits."""
        d = self.drive

        def availability(entry: Entry) -> str:
            status = "In stock" if int(d.read_text(entry)) > 0 else "Sold out"
            return f"#!/bin/sh\necho '{status}'\n"

        stock = d.write("stock.txt", "12\n").entry
        first = self.review("report.sh", availability(stock), stock, exec=False)
        self.check(first, (stock, stock, "current"))

        updated = d.write(stock, "9\n").entry
        self.check(first, (stock, updated, "changed"))

        # Separate the writes with different bytes. Changing only the executable
        # bit would keep the first content writer and its recorded reads.
        draft = d.write(first, "Review pending\n").entry
        second = self.review(draft, availability(updated), updated, exec=True)
        self.assertEqual(first.cid, second.cid)
        self.assertEqual((first.exec, second.exec), (False, True))
        self.check(second, (updated, updated, "current"))

        # Replace the bytes again so the restore has to recover the report.
        draft = d.write(second, "Under revision\n").entry
        restored = d.restore(draft, rev=first.rev).entry
        self.assertEqual(restored.id, first.id)
        self.assertGreater(restored.rev, draft.rev)
        self.assertEqual((restored.exec, restored.mod_time), (first.exec, first.mod_time))
        self.assertEqual(d.read_text(restored), availability(stock))
        self.assertEqual(d.read_bytes(restored), d.read_bytes(second))
        self.check(restored, (stock, updated, "changed"), writer=first)

    def test_duplicate_input(self) -> None:
        """A review can compare two revisions while tracking just the newest one."""
        d = self.drive
        first = d.write("estimate.txt", "Hours: 12\n").entry
        before = int(d.read_text(first).split(": ")[1])
        report = self.review("estimate-review.md", f"Allow {before} hours.\n", first, first)
        self.check(report, (first, first, "current"), reads=(first,))

        second = d.edit(first, "12", "18").entry
        self.check(report, (first, second, "changed"), reads=(first,))

        # The commit keeps distinct reads in order. The report tracks the
        # newest revision regardless of which version we read first.
        after = int(d.read_text(second).split(": ")[1])
        report = self.review(report, f"Estimate rose from {before} to {after} hours.\n", first, second, first)
        self.check(report, (second, second, "current"), reads=(first, second))

        report = self.review(report, f"Allow {after} hours, up from {before}.\n", second, first, second)
        self.check(report, (second, second, "current"), reads=(second, first))

        # Returning to the first estimate invalidates the comparison.
        third = d.edit(second, "18", "12").entry
        self.check(report, (second, third, "changed"), reads=(second, first))

    def test_same_session(self) -> None:
        """The default stale list skips edits made in the report writer's session."""
        d = self.connect(session="reviewer")
        other = self.connect(session="other")
        deadline = d.write("deadline.txt", "Friday\n").entry
        day = d.read_text(deadline).strip()
        report = self.review("notice.md", f"Apply by {day}.\n", deadline, drive=d)
        self.assertEqual(report.actor.session, "reviewer")
        self.check(report, (deadline, deadline, "current"))

        # History and stale --all show this change even while stale is quiet.
        revised = d.edit(deadline, "Friday", "Monday").entry
        self.assertEqual(revised.actor.session, report.actor.session)
        self.check(report, (deadline, revised, "changed"), quiet=True)

        # A different session edits the same source. The report now appears
        # in the default list, still compared with the original read.
        latest = other.edit(revised, "Monday", "Tuesday").entry
        self.assertEqual(latest.actor.session, "other")
        self.check(report, (deadline, latest, "changed"))
        if self.cli("cat", report.path) != "Apply by Friday.\n":
            raise AssertionError("Editing the deadline should leave the notice unchanged")

    def test_approvals(self) -> None:
        """Approve a report and draft cleanup together after the source changes."""
        d = self.drive
        token = self.account.create_token("agent", self.name, write=True)
        agent = self.connect(token=token.secret, session="agent")
        venue = d.write("venue.txt", "Hall A").entry
        capacity = d.write("capacity.txt", "80").entry
        # Six drafts are enough to trigger the default delete hold on this small drive.
        drafts = [f"draft-{i}.txt" for i in range(6)]
        with d.change() as seed:
            for path in drafts:
                seed.write(path, "Outdated plan")

        plan = agent.change("Publish the seating plan and remove the drafts")
        plan.record_reads(venue, capacity)
        plan.write("plan.md", f"{agent.read_text(venue)} seats {agent.read_text(capacity)}.\n")
        for path in drafts:
            plan.delete(path)

        before = d.info().seq
        with self.assertRaises(Held) as pending:
            plan.commit()
        request = pending.exception.hold
        if d.info().seq != before or [h.id for h in d.holds()] != [request]:
            raise AssertionError("The pending request should leave the drive unchanged")

        # Correct the capacity while the report is still waiting for the owner.
        corrected = d.write(capacity, "72").entry
        shown = d.held(request)
        if shown.would != HoldResult(applied=1, stale=0, files=len(drafts)):
            raise AssertionError(f"Unexpected approval preview {shown.would!r}")
        listed = self.cli("approve", "--list", request).splitlines()
        if sorted(listed) != sorted(drafts):
            raise AssertionError(f"Only the drafts should be deleted, got {listed!r}")
        self.cli("approve", request, "--yes")

        # Retry the original Change to retrieve its result without publishing twice.
        approved = d.info().seq
        done = plan.commit()
        report = done.results[0].entry
        if done.seq != approved or d.info().seq != approved or d.holds():
            raise AssertionError("Replay should return the approved commit exactly once")
        if {entry.path for entry in d.list()} != {venue.path, capacity.path, "plan.md"}:
            raise AssertionError("Approval should publish the plan and remove the drafts")
        if self.cli("cat", report.path) != "Hall A seats 80.\n":
            raise AssertionError("The approved plan should retain the original capacity")
        self.check(report, (venue, venue, "current"), (capacity, corrected, "changed"))

    def test_lost_reply(self) -> None:
        """Retry a quote after the server saves it but the reply is lost."""
        d = self.drive
        proxy = self.proxy()
        writer = self.connect(url=proxy.url, patience=0, session="reviewer")
        quantity = d.write("quantity.txt", "12\n").entry
        price = d.write("unit-price.txt", "5\n").entry

        total = int(writer.read_text(quantity)) * int(writer.read_text(price))
        quote = writer.change("Quote the order", key="quote-42")
        quote.record_reads(quantity, price)
        quote.write("quote.md", f"Total: ${total}\n")

        # The proxy waits for the server to apply the commit before disconnecting.
        proxy.fault = lambda method, path: "drop" if path.endswith("/commits") else None
        try:
            with self.assertRaises(Unavailable):
                quote.commit()
        finally:
            proxy.fault = lambda method, path: None

        # A second client can already see the quote and both original inputs.
        report = d.stat("quote.md")
        self.check(report, (quantity, quantity, "current"), (price, price, "current"))
        revised = d.edit(quantity, "12", "18").entry

        # Retry the same change with its original key and recorded reads.
        receipt = quote.commit()
        attempts = sum(method == "POST" and path.endswith("/commits") for method, path in proxy.seen)
        if attempts != 2:
            raise AssertionError(f"Expected two commit attempts, got {attempts}")
        if receipt.seq != report.rev or receipt.results[0].entry != report:
            raise AssertionError("The retry should return the original quote")
        writes = [event.seq for event in d.history(report.path)]
        if writes != [report.rev] or d.info().seq != revised.rev:
            raise AssertionError(f"Expected one quote revision, got {writes}")
        if self.cli("cat", report.path) != "Total: $60\n":
            raise AssertionError("The retry should preserve the original total")
        self.check(report, (quantity, revised, "changed"), (price, price, "current"))

    def test_read_history(self) -> None:
        """Find a review's original writer after a whole history page of renames."""
        d = self.drive
        stock = d.write("stock.txt", "42\n").entry
        count = int(d.read_text(stock))
        writer = self.review("inventory.md", f"{count} boxes available.\n", stock)

        # The writer lookup starts with 20 changes. Give each move its own commit
        # so that the first page has no content write at all.
        report = writer
        moves = []
        for number in range(1, 21):
            report = d.move(report, f"inventory-{number}.md").entry
            if report.id != writer.id or report.cid != writer.cid:
                raise AssertionError(f"Move {number} changed the file or its contents")
            moves.append(report.rev)

        # Follow this entry through the name changes, including the original write.
        expected = [("move", rev) for rev in reversed(moves)] + [("put", writer.rev)]
        self.assertEqual([(event.kind, event.seq) for event in d.history(report)], expected)
        # Ask by the current name for one more than the CLI's default 20 commits.
        rows = self.cli("history", "--json", "-n", "21", report.path).splitlines()
        events = [json.loads(row) for row in rows]
        self.assertEqual(
            [(row["entry"]["id"], row["entry"]["rev"], row["kind"]) for row in events],
            [(writer.id, rev, kind) for kind, rev in expected],
        )

        self.check(report, (stock, stock, "current"), writer=writer)
        corrected = d.edit(stock, "42", "37").entry
        self.check(report, (stock, corrected, "changed"), writer=writer)
        history = self.cli("history", "--inputs", report.path)
        if f"commit {writer.rev} " not in history or stock.path not in history or "changed" not in history:
            raise AssertionError(f"Expected the original inventory write and changed stock in {history!r}")


def main() -> None:
    names = [name.removeprefix("test_") for name in unittest.defaultTestLoader.getTestCaseNames(SourceReview)]
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("scenarios", nargs="*", metavar="NAME", help="Defaults to all: " + ", ".join(names))
    args = parser.parse_args()
    for name in args.scenarios:
        if name not in names:
            parser.error(f"Unknown scenario {name!r}. Choose from {', '.join(names)}.")
    selected = args.scenarios or names
    suite = unittest.TestSuite(SourceReview("test_" + name) for name in selected)
    result = unittest.TextTestRunner(stream=sys.stdout, verbosity=2).run(suite)
    if not result.wasSuccessful():
        raise SystemExit(1)


if __name__ == "__main__":
    main()
