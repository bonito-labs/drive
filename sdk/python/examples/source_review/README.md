# Check a report's sources from Python and the CLI

A warehouse changes a count after a shipment summary has been saved.
Which count did the report use? Did the other warehouse change too?
Run [the summary](run.py) to compare the recorded revisions
with the files on the drive today.

## Run from PowerShell

Use Python 3.10 or newer and an existing Bonito executable. From the
repository root, point `BONITO_BIN` at that executable in the current shell.
The example uses the SDK in this tree and needs no Python packages.

```powershell
$env:BONITO_BIN = (Resolve-Path .\bonito.exe).Path
$example = '.\sdk\python\examples\source_review\run.py'
python -I -S -B -X utf8 $example summary
python -I -S -B -X utf8 $example rename restore
python -I -S -B -X utf8 $example
```

With no names, the last command runs all ten scenarios. Each invocation uses
one temporary server on `127.0.0.1`. Each scenario gets a fresh drive and
CLI home. The [SDK test helper](../../tests/support.py) removes the temporary
server on exit. You do not need to sign in or choose a drive. If you omit
`BONITO_BIN`, the test helper tries to build the CLI with Go.

On macOS or Linux, run the same example from the repository root.

```sh
BONITO_BIN="$PWD/bonito" python3 -I -S -B -X utf8 sdk/python/examples/source_review/run.py summary
```

## Read the output

The summary starts at 30 boxes. When the west warehouse corrects 12 to 15,
the saved total stays at 30 until a reviewer writes a new summary for 33.
Each line shows the file ID and revision as `id@revision`. On the report line,
`writer` is the revision that supplied the bytes. It can precede a rename,
a metadata change or a restore. For each input, compare `read` with `now`.
A new revision can still be current when its bytes are unchanged.

The Python pattern is to read the exact entries you record. Every output in
one change shares those reads. Use a separate change for unrelated notes.

```python
east = drive.stat("east.txt")
west = drive.stat("west.txt")
total = sum(int(drive.read_text(item)) for item in (east, west))
with drive.change("Review the shipment") as change:
    change.record_reads(east, west)
    change.write("summary.md", f"Ship {total} boxes.\n")
```

[The checks](checks.py) compare `drive.inputs(report)` and
`bonito history --inputs --json` against the entries from the scenario.
They verify the writer, commit reads, input IDs, revisions, paths and states,
reject incomplete history and compare both the default
`bonito stale --json` list and `bonito stale --all --json`.
A quiet default list alone cannot establish that a report is current.

| Run by name | What the check demonstrates |
| --- | --- |
| `metadata` | Executable bits can change on both files without changing the content writer. |
| `restore` | Two writers produced identical bytes with different metadata. Restoring the earlier version recovers its reads. |
| `rename` | Reusing the source name leaves the report tied to the moved original. |
| `summary` | Only one of two warehouse counts changes. A new summary pins the correction. |
| `duplicate_input` | Identical reads collapse. The commit keeps distinct revisions in order and the status uses the newest one. |
| `approvals` | A real hold delays publication. The CLI approves the change after a correction and replay returns the approved commit. |
| `lost_reply` | A loopback proxy drops a successful reply. Retrying the same change publishes the quote only once. |
| `same_session` | The writer's edit appears with `--all`. Another session's edit also appears in the default list. |
| `deleted_original` | An identical replacement has another ID. The old source stays gone until a new review. |
| `read_history` | Twenty moves push the original writer onto the second page. The CLI still finds the writer and the live path. |

## Run as regression tests

```powershell
python -I -S -B -X utf8 -m unittest discover -s .\sdk\python\tests -p test_source_review.py -v
```

The [test module](../../tests/test_source_review.py) runs the same script.
Both commands exit nonzero on failure.
