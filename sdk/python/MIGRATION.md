# Migrating Python workflows on Bonito Drive

Run all 12 examples from the repository root, or choose one by name.
Use Python 3.10+ and Go 1.26+ with the build dependencies cached. For an
offline run with a prebuilt local binary, point `BONITO_BIN` at its absolute
path to skip the [test helper's](tests/support.py) Go build.

```sh
python3 -I -B sdk/python/tests/test_migration.py
python3 -I -B sdk/python/tests/test_migration.py -k guarded_edit
```

Each example gets a new drive on a temporary server at `127.0.0.1`.
All accounts, approvals and files are disposable. The runner ignores your
usual drive, server URL and token. Use underscores for spaces with `-k`.

These examples run both the existing and updated patterns against the
same checkout of the Python SDK.
The older-server notes link to compatibility fixtures. Running this guide
does not install or contact another version.

| Workflow | Existing pattern | When to switch | Errors exercised |
| --- | --- | --- | --- |
| [Upload](#upload) | Path and `base` | Pass an `Entry` when names can be reused. | `Stale` |
| [Change](#change) | Explicit `commit()` | Use `with` to abort a batch on errors. | `EditNotFound`, `Invalid` |
| [Approval](#approval) | One-shot edit | Keep the `Change` for the receipt after approval. | `Held`, `Invalid` |
| [Guarded edit](#guarded-edit) | Edit by name | Edit by `Entry` to follow a move. | `EditAmbiguous`, `EditNotFound` |
| [Append](#append) | Rewrite the log | Use `append` for independent rows. | `Stale`, `AppendUnconfirmed` |
| [Watch](#watch) | Poll `changes` | Process whole commits with `watch`. | `DriveReset` |
| [Folder snapshot](#folder-snapshot) | Act on a path | Delete with the reviewed folder and drive sequence. | `Invalid`, `Held`, `Stale` |
| [List](#list) | Current children | Pin `as_of` to reproduce a review. | `BadName` |
| [Restore](#restore) | Restore by name | Select `id` and `rev` after name reuse. | `NotFound` |
| [Source reads](#source-reads) | Read a path | Use `record_reads` to track a report's inputs. | `Invalid` |
| [Reviewed undo](#reviewed-undo) | Restore one revision | Use `preview_undo` to review a whole commit. | `Invalid`, `Stale` |
| [Reconnect](#reconnect) | Connect by name | Replay a keyed change after a lost reply. | `Unavailable`, `KeyReused` |

The runner supplies `bd` (`import bonito_drive as bd`), the owner's `drive`
and a `case` fixture for local files, other clients and a loopback proxy.
`expect` checks the exact exception class, `.code` and, when given, `.message`.
In application code catch the exception and inspect its fields. Messages
can include paths, server addresses and generated IDs. The runner checks
the signatures below against the SDK, omitting `self` and parameter types.
Arguments after `*` are keyword-only.

## Upload

```text
Drive.upload(local_path, path, *, base=None, on_conflict='refuse', message='') -> Written
Drive.stat(path) -> Entry
Drive.read_bytes(file, *, start=0, length=None, rev=None) -> bytes
```

A path creates a file. Adding `base` checks the revision at that name.
Two files saved together can share a revision. Pass the reviewed `Entry`
to check identity too. Upload a stable local file and handle local `OSError`
separately from SDK refusals.

```python
from pathlib import Path

local = Path(case.folder()) / "order.csv"
path = "live/order.csv"
local.write_bytes(b"job,qty\n101,400\n")
first = drive.upload(local, path).entry
local.write_bytes(b"job,qty\n101,500\n")
saved = drive.upload(local, path, base=first.rev)
assert saved.entry.id == first.id

with drive.change("Prepare two jobs") as batch:
    batch.write(saved.entry, "job,qty\n101,600\n")
    batch.write("next/order.csv", "job,qty\n102,200\n")
reviewed = drive.stat(path)
with drive.change("Rotate queues") as rotate:
    rotate.move("live", "archive")
    rotate.move("next", "live")
other = drive.stat(path)
assert other.rev == reviewed.rev and other.id != reviewed.id

local.write_bytes(b"job,qty\n101,700\n")
with expect(bd.Stale, "stale",
            "archive/order.csv changed since you read it. Read it again, then redo your change."):
    drive.upload(local, reviewed)
moved = drive.stat("archive/order.csv")
assert moved.id == reviewed.id and drive.read_bytes(moved) == b"job,qty\n101,600\n"
updated = drive.upload(local, moved)
assert drive.read_bytes(updated.entry) == local.read_bytes()
assert drive.stat(path) == other
```

The default `'refuse'` stops on a move. A single upload with `'merge'` or
`'copy'` can follow the ID and even bring a deleted file back. Check
`Written.outcome` and `Written.copy` before deciding which file to open.

## Change

```text
Drive.change(message='', *, key='') -> Change
Change.write(path, data, *, base=None, on_conflict='refuse', exec=None) -> None
Change.edit(path, old, new, *, all=False) -> None
Change.commit() -> Committed
```

An explicit `commit()` returns a receipt. A `with` block commits staged
operations on clean exit and exposes the receipt as `change.result`.
Catch exceptions **outside** the block so a failed second edit cannot
leave the first one queued for submission.

```python
old, new = "quantity: 400\n", "quantity: 1400\n"
draft = drive.change("Open print order")
draft.write("order.txt", old)
draft.write("job.txt", old)
created = draft.commit()
order, job = (item.entry for item in created.results)

with expect(bd.EditNotFound, "invalid",
            "The old text was not found. Read the file again and copy the text exactly."):
    with drive.change("Increase print run") as attempt:
        attempt.edit(order, old, new)
        attempt.edit(job, "quantity: 500\n", new)
assert attempt.result is None and drive.info().seq == created.seq

with drive.change("Increase print run") as change:
    change.edit(order, old, new)
    change.edit(job, old, new)
receipt = change.result
assert receipt.seq == created.seq + 1
assert all(drive.read_text(e.path) == new for e in (order, job))
repeated = change.commit()
assert repeated is receipt and drive.info().seq == receipt.seq
with expect(bd.Invalid, "invalid", "This change is committed. Start another one."):
    change.edit(job, new, old)
```

## Approval

```text
Account.create_token(label, drive, *, folder='', write=False, kind='agent', ttl=None) -> NewToken
Drive.holds() -> builtins.list[Hold]
Drive.held(hold_id) -> HeldDetail
Drive.settle(hold_id, *, approve, mark='') -> HoldResult
```

A sandbox edit to `AGENTS.md` can raise `Held` and wait for approval.
A one-shot call gives you `error.hold`.
Keep the `Change` if you need its receipt later. Here the test acts as
both parties. In a real workflow the person reviews the proposal and
decides on their own device.

```python
from datetime import timedelta

original = drive.write("AGENTS.md", "Run unit tests.\n").entry
token = case.account.create_token("editor", drive.name, kind="sandbox",
                                  write=True, ttl=timedelta(hours=1))
editor = case.connect(token=token.secret)
with expect(bd.Held, "held") as first:
    editor.edit(original.path, "unit", "manual")
drive.settle(first.exception.hold, approve=False)
assert drive.stat(original.path) == original

proposal = editor.change("Expand test coverage")
proposal.edit(original, "unit", "all")
with expect(bd.Held, "held") as pending:
    proposal.commit()
request = pending.exception.hold
assert [h.id for h in drive.holds()] == [request]
assert request and editor.held(request).would is None
assert drive.read_text(original.path) == "Run unit tests.\n"
shown = drive.held(request)
commit, = shown.commits
op, = commit.ops
assert (op["id"], op["path"], op["base"]) == (original.id, original.path, original.rev)
assert commit.outcomes == ("applied",)
assert shown.would == bd.HoldResult(applied=1, stale=0, files=0)
with expect(bd.Invalid, "invalid",
            "To let this go ahead, send the mark of what was shown to the person. "
            "The answer that shows what waits has it."):
    drive.settle(request, approve=True)
decision = drive.settle(request, approve=True, mark=shown.mark)
assert decision == shown.would
approved = drive.stat(original.path)
saved = proposal.commit()
assert saved.seq == approved.rev == drive.info().seq and not drive.holds()
assert saved.results[0].entry == approved and drive.read_text(approved) == "Run all tests.\n"
```

## Guarded edit

```text
Drive.edit(path, old, new, *, all=False, message='') -> Written
Change.edit(path, old, new, *, all=False) -> None
```

Pass an `Entry` to follow the file's ID to its **latest text**. Guard the
edit with enough exact text to match once. A standalone `drive.edit` can
retry on newer text. A staged edit can raise `Stale` at commit, in which
case review the whole change again.

```python
path, proof = "live/order.txt", "proofs/1187.txt"
template = "copies: 400\nfinish: matte\nsample: matte\n"
order = drive.write(path, template).entry
drive.move(order, proof)
replacement = drive.write(path, template).entry
drive.edit(path, "copies: 400\n", "copies: 600\n")
assert drive.read_text(proof) == template

with expect(bd.EditAmbiguous, "invalid",
            "The old text occurs 2 times (lines 2, 3). "
            "Include more of the text around it, or replace all of them."):
    drive.edit(order, "matte", "gloss")
with drive.change("Finish the original order") as change:
    change.edit(order, "finish: matte\n", "finish: gloss\n")
assert drive.stat(proof).id == order.id
assert drive.read_text(proof) == "copies: 400\nfinish: gloss\nsample: matte\n"
before = drive.info().seq
with expect(bd.EditNotFound, "invalid",
            "The old text was not found. Read the file again and copy the text exactly."):
    with drive.change() as change:
        change.edit(replacement, "copies: 600\n", "copies: 800\n")
        change.edit(order, "finish: matte\n", "finish: foil\n")
assert drive.info().seq == before
assert drive.read_text(path) == "copies: 600\nfinish: matte\nsample: matte\n"
```

## Append

```text
Drive.write(path, data, *, base=None, on_conflict='refuse', exec=None, message='') -> Written
Drive.append(path, lines, *, message='') -> Written
```

Rewriting a whole file can conflict with another worker's rows. Use
`append` for independent batches on an existing empty or newline-terminated
UTF-8 file. The batch limit is 64 KiB including the final newline, which the
SDK adds if missing. The resulting file must fit in 32 MiB.

```python
path = "results.csv"
reviewed = drive.write(path, "job,status\n1,done\n").entry
original = drive.read_text(reviewed)
other = case.connect(session="press-b")
other.write(reviewed, original + "2,done\n")
batch = "3,done\n4,done"
with expect(bd.Stale, "stale",
            "results.csv changed since you read it. Read it again, then redo your change."):
    drive.write(reviewed, original + batch + "\n")
saved = drive.append(reviewed, batch, message="Press A finished jobs 3 and 4")
assert drive.read_text(saved.entry) == "job,status\n1,done\n2,done\n3,done\n4,done\n"

corrected = other.edit(path, "\n1,done\n", "\n1,reprint\n").entry
with expect(bd.Stale, "stale", "The earlier text changed. Read the file before appending."):
    drive.append(saved.entry, "5,done")
assert drive.stat(path) == corrected

# Simulate losing both answers after the server saves the next row.
proxy = case.proxy()
proxy.fault = lambda method, url: "drop" if url.endswith("/commits") else None
writer = case.connect(proxy.url, session="press-a", patience=0)
with expect(bd.AppendUnconfirmed, "unavailable") as lost:
    writer.append(corrected, "5,done", message="Finish job 5")
err = lost.exception
assert err.added_bytes == len(b"5,done\n") and err.base == corrected
event, = drive.history(id=err.base.id, session=err.session)
assert event.prev_rev == err.base.rev and event.message == err.commit_message
assert event.entry.actor.user == case.account.me().user.id
assert drive.read_bytes(event.entry) == drive.read_bytes(err.base) + b"5,done\n"
```

After `AppendUnconfirmed` **do not resend**. Rows may still arrive. Check
the history and exact bytes as above. The test uses one unique session with
one event. In a busy session examine every candidate. Catch this exception
before its superclass `Unavailable`.

## Watch

```text
Drive.changes(after=0) -> Iterator[Event]
Drive.watch(after=None) -> Watcher
Watcher.close() -> None
```

`changes()` starts at zero and finishes after draining events. `watch()`
defaults to **now**, waits for more commits and reconnects. Record the
epoch and the last fully processed commit's sequence together. Check the
epoch before resuming. Close the watcher when stopping early.

```python
from threading import Timer

def read_one(watcher):
    deadline = Timer(5, watcher.close)  # bound this demonstration
    deadline.start()
    try:
        return next(watcher)
    finally:
        deadline.cancel()

drive.write("catalog.txt", "spring")
start = drive.info()
with drive.change("Queue the job") as change:
    change.write("order.txt", "500 copies")
    change.write("job.txt", "press 2")
drive.write("receipt.txt", "queued")
events = tuple(drive.changes(after=start.seq))
assert [e.entry.path for e in events] == ["order.txt", "job.txt", "receipt.txt"]

with drive.watch(after=start.seq) as watch:
    first = read_one(watch)
    assert first == bd.Commit(events[0].seq, events[:2])
    checkpoint = (start.epoch, first.seq)
assert next(watch, None) is None and watch.seq == first.seq
epoch, seq = checkpoint
if drive.info().epoch != epoch:
    raise RuntimeError("History changed. Reopen the drive and list it again.")
with drive.watch(after=seq) as resumed:
    second = read_one(resumed)
    assert second == bd.Commit(events[2].seq, events[2:])

with drive.watch(after=drive.info().seq + 1) as ahead:
    with expect(bd.DriveReset, "reset",
                "The resume seq is ahead or the drive history changed. Open the drive again and list it."):
        read_one(ahead)
```

A nonzero resume sequence must be at or below the current drive sequence,
and the epoch must still match the one from when you opened the drive.
The first read raises `DriveReset` if either check fails. On `DriveReset`
or an epoch mismatch, reopen the drive, rebuild from a listing and start
a fresh checkpoint. An [older server without page stamps](tests/test_watch_pages.py)
may only reveal a restore on reconnect. Losing stamps mid-watch raises
`DriveReset`. An in-flight page read can wait for the network timeout after
`close()`.

## Folder snapshot

```text
Drive.info() -> DriveInfo
Drive.move(path, to, *, base=None, message='') -> Written
Drive.delete(path, *, base=None, message='') -> Written
```

Passing a folder path lets the SDK look it up now. Folder deletion is an
exception to the general `Entry.rev` advice. Pass the folder `Entry` **and
the drive sequence you reviewed**. A child's contents can change without
changing the folder's own revision.

```python
with drive.change("Collect proofs") as batch:
    for i in range(6):
        batch.write(f"proofs/{i}.txt", "draft")
drive.move("proofs", "printed")
printed = drive.stat("printed")
moved = drive.move(printed, "archive").entry
assert moved.id == printed.id
drive.write("manifest.txt", "Six proofs ready for review\n")

token = case.account.create_token("cleanup", drive.name, write=True)
agent = case.connect(token=token.secret)
seq = agent.info().seq
folder, = agent.list(glob="archive", as_of=seq)
assert folder.rev < seq
reviewed = tuple(e.path for e in agent.list("archive", as_of=seq))
with expect(bd.Invalid, "invalid", "archive is a folder. Give base, the drive seq you have seen."):
    agent.delete(folder)
with expect(bd.Held, "held") as pending:
    agent.delete(folder, base=seq)

request = pending.exception.hold
first = drive.held(request)
assert first.goes == reviewed and first.deleted_folders == ("archive",)
drive.write(drive.stat("archive/0.txt"), "revised")
with expect(bd.Stale, "stale",
            "What waits is no longer what was shown. Nothing was changed. Look at it again."):
    drive.settle(request, approve=True, mark=first.mark)

fresh = drive.held(request)
assert not fresh.deleted_folders_truncated and fresh.deleted_folders == ()
assert fresh.goes == reviewed[1:]
assert fresh.would == bd.HoldResult(applied=1, stale=0, files=5, kept=1)
result = drive.settle(request, approve=True, mark=fresh.mark)
assert result == fresh.would
assert [e.name for e in drive.list("archive")] == ["0.txt"]
assert drive.read_text("archive/0.txt") == "revised"
```

If the plan changes, show it again before asking for approval. An empty
`deleted_folders` on an [older server](tests/test_held_folders.py) can mean
the server omitted the field. A true `deleted_folders_truncated` means
additional trees would be removed.

## List

```text
Drive.list(folder='', *, recursive=False, glob='', as_of=0, deleted=False) -> Iterator[Entry]
```

A plain listing returns immediate children. To reproduce a past review,
save an existing sequence and read the returned entries. Reading their paths
would fetch today's files. Errors surface when the iterator is consumed.

```python
plan = drive.write("review/plan.md", "Print 400 copies.\n").entry
proof = drive.write("review/proofs/cover.md", "Approved.\n").entry
drive.write("review/costs.csv", "copies,price\n")
reviewed = drive.info().seq
drive.write(plan, "Print 600 copies.\n")
drive.delete(proof)

live = [e.path for e in drive.list("review")]
assert live == ["review/costs.csv", "review/plan.md", "review/proofs"]
docs = list(drive.list("review", recursive=True, glob="*.md", as_of=reviewed))
assert docs == [plan, proof]
assert drive.read_text(docs[0]) == "Print 400 copies.\n"
assert drive.read_text(docs[0].path) == "Print 600 copies.\n"

trash = drive.list("review", recursive=True, deleted=True)
assert [(e.id, e.deleted) for e in trash] == [(proof.id, True)]
assert list(drive.list("review", recursive=True, deleted=True, as_of=reviewed)) == []
entries = drive.list("review/")
with expect(bd.BadName, "bad_name",
            "Paths need a name between slashes, with no slash at either end."):
    list(entries)
```

Ordinary listings pin a sequence across pages. Trash stays live by default.
Avoid future sequences on [older servers](tests/test_page_snapshots.py),
where later writes can enter a paged result. If page stamps disappear or
the history changes mid-listing, discard the partial results on `DriveReset`.

## Restore

```text
Drive.restore(file, *, rev=None, to='', id='', message='') -> Written
```

A path is enough for an unambiguous deletion. If another file occupied
that name, use the reviewed ID and revision. Choose `to` for a deleted
file when restoring it elsewhere. A live file stays where it is.
The [CLI's folder rollback](../../docs/guide.md#everyday-use) accepts `--at` and `--exact`.
This SDK's `restore` has neither option. `list(as_of=...)` only reads history.

```python
path = "orders/quote.txt"
drive.write(path, "400 copies")
drive.delete(path)
reviewed = drive.restore(path).entry
assert drive.read_text(reviewed) == "400 copies"

drive.write(reviewed, "500 copies")
drive.delete(path)
replacement = drive.write(path, "900 copies").entry
drive.delete("orders")
before = drive.info().seq
with expect(bd.NotFound, "not_found") as missing:
    drive.restore(path)
message = missing.exception.message
assert message.startswith("orders/quote.txt was deleted with a folder or more than once. "
                          "Restore the folder, or one of these by its id: ")
assert reviewed.id in message and replacement.id in message
assert drive.info().seq == before

saved = drive.restore(path, id=reviewed.id, rev=reviewed.rev, to="approved.txt").entry
assert saved.id == reviewed.id and drive.read_text("approved.txt") == "400 copies"
drive.restore("orders")
assert drive.stat(path).id == replacement.id and drive.read_text(path) == "900 copies"
```

The error's candidate list contains changing IDs and times. Keep IDs from
your review instead of parsing the text. An [older server](tests/test_restore_reuse.py)
that cannot identify files deleted with a folder can raise `NotFound` even
when an earlier file appears in the trash. Restore the folder or update the
server before choosing.

## Source reads

```text
Drive.read_text(file, *, rev=None) -> str
Change.record_reads(*entries) -> None
Drive.inputs(file, *, rev=None) -> Origin
```

A plain read leaves no record on your next write. Pass the same `Entry`
to the read and `record_reads`. The read list applies to the whole commit.
Keep unrelated writes separate.

```python
path = "orders/quantity.txt"
drive.write(path, "400")
copies = drive.read_text(path)
note = drive.write("note.md", f"Print {copies} copies.").entry

order = drive.stat(path)
copies = drive.read_text(order)
with drive.change("Review print quantity") as change:
    change.record_reads(order)
    change.write("review.md", f"Print {copies} copies.")
review = change.result.results[0].entry
fresh = drive.inputs(review)
assert not fresh.incomplete and not fresh.changed
assert fresh.inputs[0].state == "current"

updated = drive.write(order, "1400").entry
assert drive.read_text(path) == "1400"
assert drive.read_text(order) == drive.read_text(path, rev=order.rev) == "400"
assert drive.inputs(note).inputs == ()
origin = drive.inputs(review)
assert not origin.incomplete and origin.changed
source, = origin.inputs
assert (source.id, source.rev, source.state) == (order.id, order.rev, "changed")
assert source.now == updated

# Compare the old and new quantities while revising the report itself.
prior = drive.read_text(review)
now = drive.read_text(updated)
with drive.change("Revise the review") as update:
    update.record_reads(order, updated, review)
    update.write(review, f'Print {now} copies. This replaces "{prior}"')
revised = drive.inputs("review.md")
assert not revised.incomplete and not revised.changed
assert revised.commit.reads == tuple(bd.ReadRef(e.id, e.rev) for e in (order, updated, review))
remaining, = revised.inputs
assert (remaining.id, remaining.rev) == (updated.id, updated.rev)
with expect(bd.Invalid, "invalid", "Pass a file Entry with its id and revision."):
    drive.change().record_reads(drive.stat("orders"))
```

Use `origin.commit.reads` for the visible recorded revisions. The
[dependency list](../../internal/history/inputs.go) in `origin.inputs`
omits the output's own ID and keeps the newest recorded revision of
each other file. Here three reads give one dependency.

Check `origin.incomplete` first. An unknown original writer can leave
`changed=False` and no inputs. [Sparse older replies](tests/test_inputs.py)
can also omit input details. A missing record cannot establish freshness.

## Reviewed undo

```text
Drive.history(path='', *, id='', user='', session='') -> Iterator[Event]
Drive.preview_undo(seqs=(), *, session='', user='', label='', since=None, folder='') -> UndoPreview
Drive.undo(preview, *, message='') -> UndoResult
```

`restore` can return one file to its prior contents. An undo selected from
one file's history can affect **every file in that commit**. Show the
reviewer the filters, `done`, `left`, any `shared_create` warnings and any
`scope` text. The scope text can be empty even with an active `folder`.
Only submit the exact preview the reviewer accepted.

```python
report = drive.write("notes/report.md", "Approved\n").entry
drive.write(report, "Draft\n")
edit = next(drive.history(id=report.id))
recovered = drive.restore(edit.entry, rev=edit.prev_rev).entry
assert drive.read_text(recovered) == "Approved\n"

job = drive.write("press/job.txt", "Queued\n").entry
with drive.change("Start printing") as change:
    change.write(recovered, "Printed\n")
    change.write(job, "Printing\n")
seq = next(drive.history(id=report.id)).seq
with expect(bd.Invalid, "invalid", "Pass the UndoPreview returned by preview_undo."):
    drive.undo([seq])  # commit numbers alone cannot authorize an undo
whole = drive.preview_undo([seq])
assert {s.path for s in whole.done} == {report.path, job.path}
plan = drive.preview_undo([seq], folder="notes")
assert (plan.seqs, plan.folder, plan.left) == ((seq,), "notes", ())
assert [(s.path, s.action) for s in plan.done] == [(report.path, "reverted")]
assert drive.info().seq == seq
saved = drive.undo(plan, message="Correct report status")
assert saved.done == plan.done
assert drive.read_text(report.path) == "Approved\n"
assert drive.read_text(job.path) == "Printing\n"

take_back = drive.preview_undo(saved.commits)
latest = drive.write(drive.stat(report.path), "Awaiting inspection\n").entry
with expect(bd.Stale, "stale",
            "This undo changed since the preview. Review it again before continuing. "
            "If the edits look the same, check the folder history for moves or replacements.") as stale:
    drive.undo(take_back)
assert (stale.exception.completed, stale.exception.commits) == (0, ())
assert drive.stat(report.path) == latest
```

An [older reply without a review token](tests/test_undo.py) can be
displayed, but applying it raises `Invalid` (`invalid`) with “This undo
preview has no review token or commit numbers. Call preview_undo again.”
After an error inspect `error.completed` and `error.commits` for partial
work. A missing reply can hide a save even when both are empty. Check
history and review again before continuing. If the preview looks unchanged,
compare the file IDs in the folder's history. A different file can have the
same name and contents.

## Reconnect

```text
connect(url=None, token=None, drive=None, *, session='', fingerprint='', patience=10.0, timeout=60.0) -> Drive
Change.move(path, to, *, base=None) -> None
Change.commit() -> Committed
```

A positional connection by name still works. If a reply goes missing,
first reuse the same `Change` where possible. Across a reconnect rebuild
the **same request** with its original drive, token, key, message, inputs
in order and operations. Keep one key per logical change. A session labels
history and cannot replace the key.

```python
proxy = case.proxy()
token = case.server.token
with bd.connect(proxy.url, token, drive.name) as client:
    client.write("order.txt", "order 16\n")
    client.move("order.txt", "order-16.txt")
    original = client.write("order.txt", "order 17\n").entry
    drive_id = client.id

session, key = "press-shift-3", "archive-order-17"

def archive(client):
    change = client.change("Archive order 17", key=key)
    change.move(original, "order-17.txt")
    return change.commit()

# The proxy forwards the write and drops the reply. Disable automatic retry here.
proxy.fault = lambda method, path: "drop" if path.endswith("/commits") else None
host = proxy.url.removeprefix("http://")
with bd.connect(proxy.url, token, drive_id, session=session, patience=0) as client:
    with expect(bd.Unavailable, "unavailable",
                f"Lost the connection to the Bonito server at {host}, so the change "
                "may or may not be saved. Check before you try again."):
        archive(client)
saved_seq = drive.info().seq
replacement = drive.write("order.txt", "order 18\n").entry
proxy.fault = lambda method, path: None

with bd.connect(proxy.url, token, drive_id, session=session) as client:
    receipt = archive(client)
    assert receipt.seq == saved_seq and receipt.results[0].entry.id == original.id
    assert [e.seq for e in client.history(session=session)] == [saved_seq]
    assert client.read_text("order-17.txt") == "order 17\n"

    wrong = client.change("Archive order 17", key=key)
    wrong.move("order.txt", "order-17.txt")  # this name now selects order 18
    with expect(bd.KeyReused, "key_reused", "That commit key was already used for a different change."):
        wrong.commit()
    assert client.stat("order.txt") == replacement and client.info().seq == saved_seq + 1
```

The SDK also [tests replay of earlier clients' writes](tests/test_entry_rename.py)
that included both a path and an ID. This retry rule belongs to keyed
changes. Follow the separate recovery advice for [append](#append) and
[undo](#reviewed-undo).
