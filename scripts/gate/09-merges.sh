#!/bin/bash
. "$(dirname "$0")/lib.sh"
T="merge corpus per format, zero wrong merges, unclear means conflict"
out=$(go test -count=1 -v ./internal/merge/... 2>&1) || { printf '%s\n' "$out" | grep -vE '^ *(=== |--- PASS)' && fail 9 "the merge tests fail" "$T"; }
corpus=internal/merge/testdata
[ -d $corpus ] || skip 9 "there is no corpus in $corpus (the merge tests pass)" "$T"
files=$(cd $corpus && find . -name '*.txt' ! -path './fuzz/*' | tr '[:upper:]' '[:lower:]')
lacking=""
for format in 'markdown:(\.md|markdown)' 'text:(\.txt|text)' 'csv:csv' 'json:json([^l]|$)' 'jsonl:jsonl' 'yaml:(yaml|\.yml)'; do
	printf '%s\n' "$files" | grep -qE "${format#*:}" || lacking="$lacking ${format%%:*}"
done
[ -z "$lacking" ] || skip 9 "the corpus has no cases for:$lacking" "$T"
cases=$(printf '%s\n' "$files" | wc -l | tr -d ' ')
ran=$(printf '%s\n' "$out" | grep -cE '^ +--- PASS: TestCorpus/')
[ "$ran" -eq "$cases" ] || fail 9 "only $ran of the $cases cases of the corpus ran and passed" "$T"
# The corpus only grows, so fewer cases than on 2026-12-25 means that some got lost.
[ "$cases" -ge 262 ] || fail 9 "the corpus has $cases cases and had 262" "$T"
known=$(printf '%s\n' "$out" | sed -nE 's/.*[0-9]+ merged, [0-9]+ refused, ([0-9]+) wrong as in git.*/\1/p')
[ -n "$known" ] || fail 9 "the merge tests did not say how many cases are marked Known" "$T"
[ "$known" -eq 0 ] || fail 9 "$known of the $cases corpus cases are marked Known: merged though a person should choose" "$T"
tests=$(printf '%s\n' "$out" | grep -cE '^--- PASS: ')
pass 9 "$cases corpus cases of all six formats and $tests tests pass" "$T"
