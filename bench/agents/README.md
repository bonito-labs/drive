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

The client and server share a process and machine. This measures cooperative file handoffs under concurrent load. It does not measure geographic latency, competing writes to one file, mounts, model inference or the maximum number of production sandboxes. For watch streams and other Unix workloads see `go run ./bench -help`.
