# Concurrent agent handoffs

Measure how quickly independent clients can save files and read one another's results on a shared Bonito drive. Run from the repository root with Go 1.26 or newer on Windows, macOS or Linux.

```sh
go run ./bench/agents -agents 16 -rounds 10 -bytes 1024 -timeout 2m
```

The command starts a temporary disk-backed server over loopback HTTP, creates one drive and gives each worker a separate agent token and session. No existing account, drive, mount or model is involved. The temporary server and files are removed on return.

Each round has two phases.

1. All workers concurrently overwrite their own file using the previous revision as the base. The first 16 bytes identify the writer and round. The remaining bytes are zeros.
2. After all commits return, each worker looks up the next worker's file by path, checks its current revision, downloads it and verifies every byte. With one worker this is a read of its own file. The next round waits for every check.

One warmup round and setup are excluded from timing. Success prints one JSON object to stdout. A failed operation, unexpected revision, content mismatch or timeout exits nonzero rather than publishing a partial measurement.

## Reading the results

- `verified_reads` equals agents × rounds. There are just as many timed commits.
- `operations_per_second` counts one operation per commit and one per verified read, including time waiting between phases. A read can make multiple HTTP requests.
- `write_ms` and `read_ms` give nearest-rank p50, p95 and p99 latencies in milliseconds for individual operations. The read includes lookup and verification.
- `go_version`, `os`, `arch` and `gomaxprocs` describe the runtime. Record the commit, machine, disk and flags when sharing a result.

For a comparison, repeat on the same idle machine with 1, 8, 16 and 64 agents at fixed rounds and file size. Increase the rounds for longer samples. Keep enough temporary disk space for the file history. Sizes are limited to inline files of 16–65,536 bytes. Large concurrency settings can hit local connection or file descriptor limits.

In the default mode the client and server share a process and machine. All modes measure cooperative file handoffs. They do not measure competing writes to one file, mounts, model inference or the maximum number of production sandboxes. For watch streams and other Unix workloads see `go run ./bench -help`.

## Measure an existing deployment

Remote mode **writes real files and history**. Use a dedicated test drive with sufficient space and permission for unattended writes. Set `BONITO_URL` to the drive HTTPS endpoint, `BONITO_DRIVE` to the drive ID and `BONITO_TOKEN` to a write token scoped to that test drive. Supply the token through your environment's secret manager. For a relay use the drive address and set `BONITO_FINGERPRINT` to the drive key fingerprint from the host's `bonito status`. Plain HTTP is accepted only on a loopback IP.

```sh
go run ./bench/agents -remote -agents 16 -rounds 10 -timeout 5m
```

Each process uses its supplied token with independent HTTP clients and sessions per worker. The single-machine workload matches the local write and read pattern. Setup opens each client sequentially outside the timed rounds. The command prints the isolated folder name to stderr before writing. After all participants finish, remove that folder or discard the test drive. A failed run can leave partial data.

## Verify handoffs across machines

Generate a fresh ID once with `go run ./bench/agents -new-run`. Give each participating machine the same ID in `RUN`, the same build, workload and drive, and its own token. Start these commands on different machines within the timeout.

```sh
# Machine A
go run ./bench/agents -remote -run "$RUN" -shards 2 -shard 0 -agents 8 -rounds 10 -timeout 5m
# Machine B
go run ./bench/agents -remote -run "$RUN" -shards 2 -shard 1 -agents 8 -rounds 10 -timeout 5m
```

With multiple shards, each machine writes fresh files each round and publishes a marker containing the committed revisions. It waits for the next machine in a ring, then verifies that machine's files against those revisions and the expected bytes. Polls for a missing marker are spaced 100 ms apart. Never reuse an ID, even after a failed run. Budget `shards × (agents + 1) × (rounds + 1)` files including warmup and markers.

Keep all shard reports and record each client and server region. A run succeeds only if every shard succeeds. Rates and percentiles are per machine. Elapsed time includes marker coordination, reported in `remote.coordination_seconds`. Individual operation latencies exclude marker traffic and waiting. They measure client-observed round trips, not one-way propagation. Avoid adding per-machine rates or averaging percentiles.
