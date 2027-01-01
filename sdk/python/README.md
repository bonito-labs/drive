# Bonito Drive for Python

The Python client requires Python 3.10 or later and uses only the standard library.
Install it from the repository root.

```sh
python -m pip install ./sdk/python
```

Set `BONITO_URL` and `BONITO_TOKEN`, or pass `url=` and `token=` to `connect()`.
If the account has more than one drive, set `BONITO_DRIVE` or pass `drive=`
with the drive name or ID.

[Run the Python migration guide](MIGRATION.md) to try 12 workflows on a
temporary local server, including approval, recovery after a lost reply
and how to update the same file after it moves.

## Hand work to another agent

[Run the two-worker print order example](examples/order_handoff/README.md)
on a temporary local drive. It shows how to record exact source revisions,
edit a moved file and find reviews that need updating.

- [Review a print job](examples/job_review/README.md) and undo only that
  job's saves, keeping a colleague's edit and a separate job in the same session.
- [Check a weekly report](examples/report_review/README.md) against the
  dispatch tally and save the correction and reply together.

Both examples run on a temporary local drive without signing in.

[Run ten source reviews from Python and the CLI](examples/source_review/README.md)
to check which file revisions a report used, follow them through moves and
restores, and see why some edits appear only with `bonito stale --all`.

## Retry a download on Windows

Keep the `Entry` to retry the same revision, even if someone updates the file.

```python
from bonito_drive import connect

with connect() as drive:
    entry = drive.stat("press/proof.pdf")
    drive.download(entry, "Proof for review.pdf")
```

The SDK checks each distinct block once and writes it at every position.
It replaces the destination only after the download completes. If Windows
raises `PermissionError`, close any app using the file and check whether it
is read-only. To keep the original, choose an unused name in a writable folder.

After an interrupted transfer, retry `drive.download` with the same `entry`
inside a `with connect() as drive:` block. Skip `drive.stat` on retry.
Each call starts a fresh download. If another app prevented cleanup, the
chained error names the leftover `.bonito-*.tmp` file. After closing the app,
delete only that temporary file. It may be incomplete.

## Update an order and its job sheet together

Keep the `Entry` objects from your review. With an entry, `change.edit` finds
the latest text by ID, even if someone moved the file and reused its name.

```python
from bonito_drive import connect

with connect() as drive:
    order = drive.stat("live/order.txt")
    job = drive.stat("press/job.txt")

    with drive.change("Increase the print run") as change:
        change.record_reads(order, job)
        for entry in (order, job):
            change.edit(entry, "\nquantity: 400\n", "\nquantity: 1400\n")
```

The example matches `quantity: 400` with a newline before and after it.
That text must occur exactly once in each file. Catch edit errors outside
the `change` block so neither file is saved on failure. On `Stale`, review
both files again. After a lost reply or approval, call `change.commit()` on
the same change before leaving the outer `connect()` block.

For `drive.write` and `drive.upload`, pass the `Entry` you read. A path
and `base` can match a replacement with the same revision. If a move leaves
the old path empty, using that path and `base` with `on_conflict="merge"`
or `"copy"` can create a second file there.

## Append independent rows

Use `append` for UTF-8 rows that can arrive in any order. Each batch stays
together, even when two writers send identical rows. Start with an existing
empty or newline-terminated file. The 64 KiB batch limit includes the final
newline, which the SDK adds if missing. The file can grow to 32 MiB.

```python
from uuid import uuid4
from bonito_drive import AppendUnconfirmed, connect

with connect(session="worker-1") as drive:
    path = f"results-{uuid4().hex}.csv"
    header = drive.write(path, "job,status\n").entry
    try:
        drive.append(header, "1,done", message="first job")
        saved = drive.append(path, "2,done\n3,done\n", message="next jobs")
    except AppendUnconfirmed as err:
        raise SystemExit(err.message)
    print(drive.read_text(saved.entry), end="")
```

Pass the `Entry` you read to protect that file and its earlier text. A path
selects the file when the call starts. Both stop if it moves or earlier text
changes. A `Held` change awaits approval. **Do not resend** after
`AppendUnconfirmed`. Check `drive.history(id=err.base.id)` for the writer,
session, message and `prev_rev == err.base.rev`, then compare the exact bytes
at that revision with the original plus your batch.

## Review an undo

This example finds the last commit that touched `notes/report.md`. **Undo applies
to the whole commit**, which may include other files. Pass `folder="notes"` to
`preview_undo` to restrict the changes to that folder.

```python
from bonito_drive import BonitoError, connect

with connect() as drive:
    last = next(drive.history("notes/report.md"), None)
    if last is None:
        raise SystemExit("No changes to review.")
    preview = drive.preview_undo([last.seq])
    print("Reviewing commits", preview.seqs, "on", drive.name)
    if preview.scope:
        print(preview.scope)
    for step in preview.done:
        print(step.path, step.text)
        if step.shared_create:
            print("Another save also requested this file. Undo will trash it.")
    for step in preview.left:
        print("Keeping", step.path, step.text, step.lines)

    if preview.done and input("Apply this undo? [y/N] ").strip().lower() == "y":
        try:
            result = drive.undo(preview)
        except BonitoError as err:
            if err.commits:
                print("Already saved", err.completed, "changes in commits", err.commits)
            print(err.message)
            raise SystemExit("Check history and review again before retrying.")
        print("Saved undo in commits", result.commits)
```

The preview writes nothing. Confirmation sends the reviewed commit numbers and
scope back to the same drive. A change to the plan raises `Stale`. The client
does not resend an undo after a lost reply. Check history even if the error
lists no saved commits, since the reply may have gone missing after a save.
