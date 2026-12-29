"""Two workers review a print order. Run smoke.py for a temporary drive."""

from __future__ import annotations

import argparse
import io
import json
import os
import subprocess
import sys
import tempfile
import uuid

from bonito_drive import Drive, Entry, NotFound, connect


def review(worker: Drive, order: Entry, target: str | Entry) -> None:
    """Read and record the same revision, even if someone is editing the order."""
    text = worker.read_text(order)
    fields = dict(line.split(": ", 1) for line in text.splitlines())
    note = f"Order {fields['order']} needs {fields['quantity']} copies. Reviewed revision {order.rev}.\n"
    with worker.change("Review the print quantity") as change:
        change.record_reads(order)
        change.write(target, note)


def run_handoff(url: str, token: str, reviewer_token: str, drive: str, folder: str) -> None:
    live = f"{folder}/live/order.txt"
    queued = f"{folder}/print/order.txt"
    report = f"{folder}/review.md"
    note = f"{folder}/shift.md"
    initial = "order: 1187\nquantity: 400\nfinish: none\n"
    with (
        connect(url, token, drive, session="intake") as intake,
        connect(url, reviewer_token, drive, session="reviewer") as reviewer,
        tempfile.TemporaryDirectory() as home,
    ):
        if intake.name.casefold() == "drive":
            raise RuntimeError("Choose a throwaway drive other than Drive.")
        if intake.id != reviewer.id:
            raise RuntimeError("Both workers need the same drive.")
        try:
            intake.stat(folder)
        except NotFound:
            pass
        else:
            raise RuntimeError(f"Choose a new folder. {folder!r} already exists.")

        def cli(*args: str) -> str:
            env = dict(os.environ, HOME=home, BONITO_HOME=home, BONITO_URL=url,
                       BONITO_TOKEN=token, BONITO_DRIVE=intake.id, BONITO_SESSION="audit")
            env.pop("BONITO_REVIEWER_TOKEN", None)
            return subprocess.run(
                [os.environ.get("BONITO_BIN") or "bonito", *args], env=env,
                encoding="utf-8", capture_output=True, timeout=30, check=True,
            ).stdout

        # Inputs apply to the whole change. Write the unrelated note separately.
        order = intake.write(live, initial).entry
        review(intake, order, report)
        intake.write(note, "Press warmup complete.\n")
        print("Saved the review and a separate shift note in", folder)

        # Give the old name to an identical template. The saved Entry still
        # identifies the order. Include both line breaks to match a whole line.
        reviewer.move(order, queued)
        reviewer.write(live, initial)
        updated = reviewer.edit(order, "\nquantity: 400\n", "\nquantity: 1400\n").entry
        if updated.id != order.id or updated.path != queued or reviewer.read_text(live) != initial:
            raise RuntimeError("The moved order and the template must stay separate.")

        # Use the CLI to discover what changed, just as a second worker would.
        print(cli("stale", folder), end="")
        history = json.loads(cli("history", "--inputs", "--json", report))
        source = history["inputs"][0]
        if not history["changed"] or (source["id"], source["rev"]) != (order.id, order.rev):
            raise RuntimeError("The review should still refer to the original order.")
        print(cli("stale", report), end="")

        # Reopen the order by the ID recorded on the review. Save against the
        # review revision we read so a competing review cannot be overwritten.
        current = next(reviewer.history(id=source["id"])).entry
        prior = reviewer.stat(report)
        print("Earlier review", reviewer.read_text(prior).strip())
        review(reviewer, current, prior)
        print("Updated review", reviewer.read_text(report).strip())
        checked = json.loads(cli("history", "--inputs", "--json", report))
        inputs = [(item["id"], item["rev"]) for item in checked["inputs"]]
        if inputs != [(current.id, current.rev)] or checked["changed"] or cli("stale", folder):
            raise RuntimeError("Review the order again. Its sources changed during the handoff.")
        print("Verified the updated review against", current.path, "at revision", current.rev)


def configure_output() -> None:
    """Preserve names when Windows would use the local code page for a pipe."""
    if isinstance(sys.stdout, io.TextIOWrapper) and not sys.stdout.isatty():
        sys.stdout.reconfigure(encoding="utf-8")


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--drive", required=True, help="Name of a throwaway drive")
    parser.add_argument("--confirm-throwaway", action="store_true")
    args = parser.parse_args()
    drive = args.drive.strip()
    if not args.confirm_throwaway or not drive or drive.casefold() == "drive":
        parser.error("Choose a throwaway drive other than Drive and pass --confirm-throwaway.")
    url, token = os.getenv("BONITO_URL"), os.getenv("BONITO_TOKEN")
    if not url or not token:
        parser.error("Set BONITO_URL and BONITO_TOKEN, or run smoke.py for a temporary drive.")
    folder = "examples/order-handoff-" + uuid.uuid4().hex[:12]
    run_handoff(url, token, os.getenv("BONITO_REVIEWER_TOKEN") or token, drive, folder)


if __name__ == "__main__":
    configure_output()
    main()
