# Undo the quantity change and keep the foil

From the repository root on macOS or Linux, run this with Bash, jq and Go 1.26 or newer.

```sh
bash examples/order-recovery/smoke.sh
```

[The launcher](smoke.sh) builds Bonito unless `BONITO_BIN` points to an existing build. It starts a temporary loopback server, ignores your Bonito settings and cleans up on exit. No mount or account is needed.

[Follow Ann and Bo’s commands](order.sh) on one drive with two independent tokens. Expect two refusals with exit code 4.

1. Bo downloads `order.txt` and adds foil locally. Ann moves the order to `print-order.txt`, leaves an identical template at the old name and changes 400 to 1400.
2. Bo’s first upload stops because the old name now has a different ID. Bo checks the ID at the new path. A competing quantity of 900 also fails because both writers changed line 2.
3. Bo retries just the foil edit with `put --on-conflict merge`. Use the **original** `--file-id` and `--base` from `get --json`. The unchanged paper line separates the edits.
4. Ann saves a preview with `bonito undo --dry-run --json`. The script checks `done` and `left`, then passes the same file to `bonito undo --apply-review undo.json`. If the preview goes stale, stop and review a fresh one. Keep the file somewhere only you can change it.

The checks pass when the original ID at `print-order.txt` has **400 copies and foil** and the template still has 400, no foil and the same revision.
