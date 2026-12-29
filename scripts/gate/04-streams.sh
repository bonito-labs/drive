#!/bin/bash
. "$(dirname "$0")/lib.sh"
T="reading 1 MiB from the middle of a 10 GB file fetches at most 12 MiB"
need 4 "$T" serve mount unmount
gate_test 4 "$T" TestStreams 45m
