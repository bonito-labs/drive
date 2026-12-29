#!/bin/bash
. "$(dirname "$0")/lib.sh"
T="reverting one agent session keeps every later edit by others"
need 10 "$T" up connect mcp undo history
ls internal/history/*_test.go >/dev/null 2>&1 || skip 10 "there are no tests in internal/history" "$T"
out=$(go test -count=1 -v -run 'Undo' ./internal/history 2>&1) || { printf '%s\n' "$out" && fail 10 "the undo tests fail" "$T"; }
# The property that proves the line has to say so in its name.
proof=$(printf '%s\n' "$out" | grep -cE '^ *--- PASS: Test[A-Za-z0-9_]*Undo[A-Za-z0-9_]*(Later|Keeps|Others)')
[ "$proof" -gt 0 ] || fail 10 "no passing test named for Undo keeping the work of others" "$T"
export BONITO_GATE_UNDO_TESTS=$(printf '%s\n' "$out" | grep -cE '^--- PASS: ')
[ "$BONITO_GATE_UNDO_TESTS" -ge 10 ] || fail 10 "$BONITO_GATE_UNDO_TESTS undo tests of internal/history ran, and there were 10" "$T"
gate_test 10 "$T" TestUndoEndToEnd 10m
