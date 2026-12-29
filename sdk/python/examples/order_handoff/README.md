# Hand a print order to another worker

Run this from the repository root with Go and Python 3.10 or newer.

```sh
python3 sdk/python/examples/order_handoff/smoke.py
```

The example starts a temporary local server, creates two worker tokens and removes the server data when it finishes. It builds the CLI from the checkout unless you set `BONITO_BIN`.

The first worker reviews an order for 400 copies. The second moves it to the print queue, puts an identical template at the old path and raises the quantity to 1,400. Watch for the quantity diff from `bonito stale`. Only the review needs updating. The shift note stays independent.

[The example](handoff.py) uses three rules you can apply to your own workers.

1. Pass the same `Entry` to `read_text` and `change.record_reads`. Every output in that change shares the recorded inputs. Save unrelated work separately.
2. Pass the original `Entry` to `edit` to follow the order after a move. Include the line breaks around the quantity so `400` cannot match part of `1400`.
3. Use `bonito history --inputs --json` on the review to find the source ID. Read the current order by ID and save the revised review with that input. Saving identical text records no new revision and leaves the old warning in place.

## Use your own test drive

Set `BONITO_URL` and `BONITO_TOKEN` for an existing throwaway drive. Set `BONITO_REVIEWER_TOKEN` for a second worker or leave it unset to use two sessions with the same token. Both workers need write access. With `bonito` on your path, run the following in a Unix shell.

```sh
PYTHONPATH=sdk/python/src python3 sdk/python/examples/order_handoff/handoff.py \
  --drive print-shop --confirm-throwaway
```

This run leaves four files in a new folder under `examples/`. It prints the folder name for inspection.
