#!/bin/bash
. "$(dirname "$0")/lib.sh"
T="save on A visible on B: p95 under 1000 ms on a LAN, files up to 1 MiB"
need 3 "$T" serve mount unmount
gate_test 3 "$T" TestFastSync 45m
