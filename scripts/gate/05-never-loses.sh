#!/bin/bash
. "$(dirname "$0")/lib.sh"
T="1 hour of randomized faults, every acknowledged write accounted for"
# test/chaos/gate.sh, if its owner provides it, must do the full hour and exit
# non-zero for any write it cannot account for.
[ -f test/chaos/gate.sh ] || skip 5 "there is no test/chaos/gate.sh that runs the hour" "$T"
start=$(date +%s)
bash test/chaos/gate.sh
status=$?
took=$(($(date +%s) - start))
[ $status -eq 77 ] && skip 5 "test/chaos/gate.sh says it cannot run" "$T"
[ $status -eq 0 ] || fail 5 "the chaos run exited $status after ${took}s" "$T"
[ $took -ge 3600 ] || skip 5 "the chaos run passed but lasted only ${took}s" "$T"
pass 5 "the chaos run passed after ${took}s" "$T"
