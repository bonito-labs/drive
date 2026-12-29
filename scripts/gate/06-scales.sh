#!/bin/bash
. "$(dirname "$0")/lib.sh"
T="1000 clients on one Mac or 4-core Linux box, 100 writes/s, p95 commit under 250 ms"
need 6 "$T" serve
bench 6 "$T" fanout
streams=$(get fanout open value) && p95=$(get fanout commit p95) && rate=$(get fanout commits value) ||
	fail 6 "no number from the fanout benchmark" "$T"
cores=$(getconf _NPROCESSORS_ONLN)
measured="$streams streams open at once, $(round "$rate") writes/s, p95 commit $(round "$p95") ms, $(uname -s) with $cores cores"
[ "$streams" -ge 1000 ] || fail 6 "$measured" "$T"
below "$p95" 250 || fail 6 "$measured" "$T"
below "$rate" 95 && fail 6 "$measured" "$T"
[ "$(uname -s)" = Darwin ] || [ "$cores" -le 4 ] || skip 6 "this Linux box is larger than the one named ($measured)" "$T"
pass 6 "$measured" "$T"
