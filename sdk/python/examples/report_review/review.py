"""One question and one reply in a regular Drive file."""

from __future__ import annotations

import json
import re

from bonito_drive import Account, Drive, Entry, ReadRef

REPORT = "weekly.md"
REVIEW = "weekly.review.json"
TALLY = "shipped.txt"


def proposal(drive: Drive, report: Entry, tally: Entry, quote: str) -> tuple[str, str]:
    text = drive.read_text(report)
    if (not re.fullmatch(r"We shipped [0-9]+ orders\.", quote)
            or quote not in text.splitlines() or text.find(quote) != text.rfind(quote)):
        raise ValueError("Copy the complete shipment line. It must occur exactly once.")
    count = drive.read_text(tally).strip()
    if not count.isascii() or not count.isdecimal():
        raise ValueError("The dispatch tally must contain one whole number.")
    sentence = f"We shipped {count} orders."
    if sentence == quote:
        raise ValueError("The shipment count already matches the tally.")
    return text, f"{sentence} [Dispatch tally]({tally.path}) (revision {tally.rev})"


def flag(reviewer: Account, name: str, report: Entry, quote: str) -> Entry:
    drive = reviewer.open(name)
    if drive.stat(REPORT) != report:
        raise ValueError("Reopen the report before quoting it.")
    tally = drive.stat(TALLY)
    _, fix = proposal(drive, report, tally, quote)
    note = {
        "report_id": report.id, "report_rev": report.rev, "report_author": report.actor.label,
        "reviewer": reviewer.me().token.label, "quote": quote,
        "question": "Are the last two digits swapped? Please check the dispatch tally.",
        "proposed": fix,
    }
    change = drive.change("Flag a possible transposition")
    change.record_reads(report, tally)
    change.write(REVIEW, json.dumps(note, indent=2) + "\n")
    saved, = change.commit().results
    if saved.outcome != "applied":
        raise ValueError("This review already exists.")
    return saved.entry


def reply(worker: Account, name: str, review: Entry) -> Entry:
    drive = worker.open(name)
    if drive.stat(REVIEW) != review:
        raise ValueError("The review changed. Check for a reply before continuing.")
    note: object = json.loads(drive.read_text(review))
    if not isinstance(note, dict) or not isinstance(quote := note.get("quote"), str):
        raise ValueError("Expected a review with an exact quote.")
    if "reply" in note:
        raise ValueError("This review already has a reply.")
    writer = worker.me().token.label
    if writer == review.actor.label:
        raise ValueError("The reviewer and responding worker need distinct labels.")

    report, tally = drive.stat(REPORT), drive.stat(TALLY)
    origin = drive.inputs(review)
    expected = (ReadRef(report.id, report.rev), ReadRef(tally.id, tally.rev))
    if origin.incomplete or origin.changed or origin.commit is None or origin.commit.reads != expected:
        raise ValueError("The report or tally changed. Request a new review.")
    if (note.get("reviewer") != review.actor.label or note.get("report_author") != report.actor.label
            or note.get("report_id") != report.id or type(note.get("report_rev")) is not int
            or note["report_rev"] != report.rev):
        raise ValueError("The review details disagree with Drive history.")
    text, fix = proposal(drive, report, tally, quote)
    if fix != note.get("proposed"):
        raise ValueError("The tally does not support this correction.")
    note["reply"] = {"by": writer, "text": f"Checked the tally and corrected {REPORT}. {fix}"}

    # write(Entry, ...) pins both revisions. edit() would follow the latest text.
    change = drive.change("Correct the shipment count and answer the reviewer")
    change.record_reads(tally)
    change.write(report, text.replace(quote, fix, 1))
    change.write(review, json.dumps(note, indent=2) + "\n")
    corrected, answered = change.commit().results
    # Concurrent identical writes can return "unchanged" instead of raising Stale.
    if corrected.outcome != "applied" or answered.outcome != "applied":
        raise ValueError("An identical save already exists. Inspect both files before retrying.")
    return corrected.entry
