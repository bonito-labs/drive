#!/bin/bash
# scripts/gate.sh [N...]: run the 1.0 gate lines, all of them by default.
# Exit 1 if a line failed. A line that cannot be tested yet does not fail.
# BONITO_GATE_OUT names a file for the results as JSON.
set -u
cd "$(dirname "$0")/.." || exit 2
. scripts/gate/lib.sh

[ $# -gt 0 ] || set -- 1 2 3 4 5 6 7 8 9 10 11 12 13 14
scripts=()
for n in "$@"; do
	case $n in '' | *[!0-9]*) echo "usage: scripts/gate.sh [N...]" >&2 && exit 2 ;; esac
	n=$((10#$n))
	found=$(ls "scripts/gate/$(printf '%02d' "$n")"-*.sh 2>/dev/null)
	[ -n "$found" ] || { echo "there is no gate line $n" >&2 && exit 2; }
	scripts+=("$found")
done

use_binary || exit 2
rows=()
json=""
failed=0
for script in "${scripts[@]}"; do
	n=$(basename "$script")
	n=$((10#${n%%-*}))
	echo "--- $script" >&2
	log="$GATE_TMP/$n.log"
	# The line goes on screen as it runs and is kept for the table.
	bash "$script" 2>&1 | tee "$log" >&2
	status=${PIPESTATUS[0]}
	last=$(tail -n 1 "$log")
	case $last in
	"$n | "*" | "*) ;;
	*) last="$n | the script printed no result | -" && status=1 ;;
	esac
	case $status in
	0) word=pass ;;
	77) word="not yet" ;;
	*) word=FAIL && failed=1 ;;
	esac
	measured=${last#"$n | "}
	target=${measured##* | }
	measured=${measured% | *}
	rows+=("$(printf '%-3s %-8s %s | %s' "$n" "$word" "$measured" "$target")")
	json="$json${json:+,}
    {\"number\": $n, \"status\": \"$word\", \"exit\": $status, \"measured\": $(quote "$measured"), \"target\": $(quote "$target")}"
done

printf '\n%-3s %-8s %s\n' "#" result "measured | target"
printf '%s\n' "${rows[@]}"

if [ -n "${BONITO_GATE_OUT:-}" ]; then
	commit=$(git rev-parse HEAD 2>/dev/null || echo unknown)
	dirty=true
	[ -z "$(git --no-optional-locks status --porcelain 2>/dev/null || echo x)" ] && dirty=false
	printf '{\n  "commit": %s,\n  "dirty": %s,\n  "date": "%s",\n  "lines": [%s\n  ]\n}\n' \
		"$(quote "$commit")" "$dirty" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$json" >"$BONITO_GATE_OUT" || exit 2
fi
exit $failed
