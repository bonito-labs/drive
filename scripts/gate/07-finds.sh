#!/bin/bash
. "$(dirname "$0")/lib.sh"
T="grep over 100k files and 1 GiB of text: p95 under 1000 ms"
need 7 "$T" serve
bench 7 "$T" grep
files=$(get grep params files) && bytes=$(get grep params bytes) || fail 7 "no number from the grep benchmark" "$T"
[ "$files" -ge 100000 ] && [ "$bytes" -ge 1073741824 ] || fail 7 "the corpus had only $files files and $bytes bytes" "$T"
# The slowest kind of query decides, so that fast ones cannot hide it.
worst=0 which=""
for query in rare frequent absent regex nocase after_commit \
	rare_writing frequent_writing absent_writing regex_writing nocase_writing after_commit_writing; do
	p95=$(get grep $query p95) || fail 7 "no number for the $query query" "$T"
	below "$worst" "$p95" && worst=$p95 which=$query
done
first=$(get grep first_search p95) && again=$(get grep first_after_restart p50) || fail 7 "no number for the first query after a restart" "$T"
measured="$files files, slowest query ($which) p95 $(round "$worst") ms; first ever search $(round "$first") ms, first after a restart $(round "$again") ms"
below "$worst" 1000 || fail 7 "$measured" "$T"
pass 7 "$measured" "$T"
