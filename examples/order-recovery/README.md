# Undo the quantity change and keep the foil

From the repository root on macOS or Linux, run this with Bash and jq. You’ll also need Go 1.26 or newer unless you set `BONITO_BIN` to an existing Bonito binary.

```sh
bash examples/order-recovery/smoke.sh
```

[The launcher](smoke.sh) starts a temporary loopback server, ignores your Bonito settings and cleans up on exit. No mount or account is needed.

[Follow Ann and Bo’s commands](order.sh) on one drive with two independent tokens. Expect two refusals with exit code 4.

1. Bo downloads `order.txt` and adds foil locally. Ann moves the order to `print-order.txt`, leaves an identical template at the old name and changes 400 to 1400.
2. Bo’s first upload stops because the old name now has a different ID. Bo checks the ID at the new path. A competing quantity of 900 also fails because both writers changed line 2.
3. Bo retries just the foil edit with `put --on-conflict merge`. Use the **original** `--file-id` and `--base` from `get --json`. The unchanged paper line separates the edits.
4. Ann previews the undo of her quantity commit with `bonito undo --dry-run --json "$quantity" > undo.json`. The script checks that `done` contains only the order and `left` is empty, then runs `bonito undo --apply-review undo.json --json`. If the preview goes stale, stop and review a fresh one. Keep the file somewhere only you can change it.

The checks pass when the original ID at `print-order.txt` has **400 copies and foil** and the template still has 400, no foil and the same revision.
