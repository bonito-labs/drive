#!/bin/bash
# Moves the server's clock, breaks real mounts, then breaks a real server for an hour, and checks each round.
# Usage: gate.sh [SECONDS [SEED]].
set -eu
cd "$(dirname "$0")/../.."
export BONITO_BIN="${BONITO_BIN:-}"
seconds=${1:-3660}
seed=${2:-$(date +%s)}
disk=
{ [ "$(uname)" = Darwin ] || [ -n "${BONITO_CHAOS_DISK:-}" ]; } && disk=-chaos.disk
# broken NAME ARGS... fails if the test fails or if no such test ran.
broken() {
	local name=$1 log
	shift
	log=$(mktemp "${TMPDIR:-/tmp}/bonito-chaos.XXXXXX")
	go test -count=1 -timeout 3h -run "^$name\$" -v ./test/chaos/ -args -chaos.seed "$seed" "$@" 2>&1 | tee "$log"
	local status=${PIPESTATUS[0]}
	grep -q "^--- PASS: $name " "$log" || status=1
	rm -f "$log"
	[ "$status" -eq 0 ] || { echo "$name failed" >&2 && exit "$status"; }
}
broken TestClockJumps -chaos.seeds 25 -chaos.steps 1500
broken TestMountsKeepEveryLine -chaos.for "$((seconds / 6))s" -chaos.round 1m
broken TestServerKeepsEveryEdit -chaos.for "${seconds}s" -chaos.round 2m $disk
