# Review one print job

An agent changes 400 copies to 1,400 and writes a packing note. Between those saves it records a separate shift note in the same session. A colleague chooses foil, moves the order to `press/order.txt` and puts an identical copy at the old name.

From the repository root, use Go and Python 3.10 or newer. Each command starts a fresh loopback server and removes its data on exit. The test helper builds Bonito unless you set `BONITO_BIN`. No sign-in is needed. The pilot ignores your configured drive and credentials.

```sh
python3 sdk/python/examples/job_review/pilot.py
python3 sdk/python/examples/job_review/pilot.py --undo
```

The first run only previews. In the second, check the new preview and type **`undo order-1187`**. Any other response cancels. Expect 400 copies with foil at the moved path. The packing note goes to trash. The shift note and the replacement keep their IDs and contents.

## Try the controls

- Add `--job shift-note` to the second command and type `undo shift-note`. Only the shift note goes to trash.
- Add `--late-edit` to the second command and type `undo order-1187`. The colleague changes the quantity to 800 just before undo. Expect a stale review and exit code 1. Nothing is undone.

## How the scope is chosen

[Recording](jobs.py) starts a named job. Each write records the returned commit number, actor, output ID, path, revision and known input references. `finish()` returns a JSON-compatible receipt for a trusted supervisor. The [pilot](pilot.py) keeps receipts in memory. Each save writes one file in an existing folder.

The supervisor verifies the drive, history epoch and recorded saves, then calls `preview_undo` with those commit numbers alone. Start and end markers can span other jobs. If a step needs a person or a file has a shared creation, the entire job stops. Confirmation sends the original preview once. After a stale review or lost reply, check history before taking further action.

Run the focused checks from `sdk/python`.

```sh
python3 -m unittest discover -s tests -p test_job_review.py
MYPYPATH=src:tests python3 -m mypy --strict examples/job_review tests/test_job_review.py
```
