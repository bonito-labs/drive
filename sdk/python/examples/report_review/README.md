# Review a number in a weekly report

An editor flags a questionable number and an analyst replies. The Python SDK
stores their exchange in an ordinary Drive file alongside the weekly report.

From the repository root, run this with Python 3.10+ and Go 1.26+.

```sh
python3 -B sdk/python/examples/report_review/run_review.py
```

The script builds the CLI from this checkout unless you set `BONITO_BIN`.
It starts a temporary server on loopback, creates two write tokens on a
disposable drive and removes the server data on exit. No sign-in is needed.

The editor quotes **“We shipped 481 orders.”** The analyst checks the tally,
replies and changes the count to **418**. The script prints both files and
the recorded source revision. Look for `shipped.txt revision 1 current`.

## How the handoff works

1. [`flag`](review.py) accepts one exact, unique shipment line. It saves
   `weekly.review.json` with the original quote, author, reviewer, proposed
   correction and `weekly.md` ID and revision. The worker names are token
   labels. `record_reads` links the review to the report and tally it used.
2. Pass the returned review `Entry` to `reply`. The analyst checks both
   recorded revisions, including their IDs, and recomputes the correction.
   Replacing a file with an identical copy or changing the proposal stops
   the handoff.
3. The analyst writes the report and reply in one change using both pinned
   entries. The corrected report links to the tally. `drive.inputs(corrected)`
   shows if that source later changes. Recording a read does not lock it.

If the review changes, a reply already exists or a save is uncertain, inspect
both files and their history before retrying. Rerun the script for a fresh
drive. To run just the example tests from the repository root, use

```sh
python3 -B -m unittest discover -s sdk/python/tests -p 'test_report_review_example.py' -v
```
