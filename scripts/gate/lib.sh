# Sourced by gate.sh and by every gate line, from anywhere. bash 3.2.
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
cd "$ROOT" || exit 2

GATE_TMP=$(mktemp -d "${TMPDIR:-/tmp}/bonito-gate.XXXXXX") || exit 2
# Every throwaway home, and so every mount of a line, goes below GATE_TMP.
# Removing through a live mount would delete the files of the drive.
mounts() {
	local real
	real=$(cd "$GATE_TMP" 2>/dev/null && pwd -P) || return 0
	mount | sed -n 's/^.* on \(.*\) (.*$/\1/p; s/^.* on \(.*\) type .*$/\1/p' | grep -F -- "$real/"
}
detach() {
	mounts | while IFS= read -r point; do
		umount -f "$point" 2>/dev/null || fusermount -uz "$point" 2>/dev/null
	done
}
finish() {
	detach
	[ -z "$(mounts)" ] || { echo "left $GATE_TMP: something is still mounted in it" >&2 && return; }
	rm -rf "$GATE_TMP"
}
trap finish EXIT
trap 'exit 130' INT TERM HUP

# use_binary builds bonito once; gate.sh hands it to the lines it runs.
use_binary() {
	if [ -z "${BONITO_BIN:-}" ]; then
		go build -o "$GATE_TMP/bonito" ./cmd/bonito || return 1
		export BONITO_BIN="$GATE_TMP/bonito"
	fi
}

# result NUMBER STATUS MEASURED TARGET prints the last line and ends the script.
result() {
	printf '%s | %s | %s\n' "$1" "$(printf '%s' "$3" | tr '\n|' '  ')" "$4"
	exit "$2"
}
pass() { result "$1" 0 "$2" "$3"; }
fail() { result "$1" 1 "$2" "$3"; }
# skip NUMBER REASON TARGET: nothing can prove the line yet.
skip() { result "$1" 77 "not testable yet: $2" "$3"; }

# missing NAME... prints those of the commands that bonito help does not list.
missing() {
	local help name lacking=""
	mkdir -p "$GATE_TMP/home"
	help=$(env -i PATH="$PATH" HOME="$GATE_TMP/home" BONITO_HOME="$GATE_TMP/home/bonito" "$BONITO_BIN" help) || help=""
	for name in "$@"; do
		printf '%s\n' "$help" | grep -qE "^  $name( {2,}|\$)" || lacking="$lacking${lacking:+, }$name"
	done
	printf '%s' "$lacking"
}

# need NUMBER TARGET NAME... skips the line unless bonito has every command.
need() {
	local n=$1 target=$2 lacking
	shift 2
	use_binary || fail "$n" "bonito does not build" "$target"
	lacking=$(missing "$@")
	[ -z "$lacking" ] || skip "$n" "bonito has no command: $lacking" "$target"
}

# bench NUMBER TARGET SCENARIO measures against a throwaway server and leaves
# the report in $REPORT.
bench() {
	REPORT="$GATE_TMP/bench.json"
	go run ./bench -target serve -only "$3" -o "$REPORT" || fail "$1" "the $3 benchmark failed" "$2"
}

# get SCENARIO METRIC FIELD reads one number of $REPORT.
get() { go run ./bench get "$REPORT" "$@"; }

# below A B is true if the number A is under B.
below() { awk -v a="$1" -v b="$2" 'BEGIN { exit !(a != "" && a + 0 < b + 0) }'; }

round() { awk -v a="$1" 'BEGIN { printf "%.1f", a }'; }

# quote prints a JSON string.
quote() {
	printf '"%s"' "$(printf '%s' "$1" | tr '\000-\037' ' ' | sed 's/\\/\\\\/g; s/"/\\"/g')"
}

# gate_test NUMBER TARGET NAME TIMEOUT runs one test of test/gate. The test
# leaves "pass, fail or skip<TAB>what it measured" and the line ends with that.
gate_test() {
	local n=$1 target=$2 name=$3 limit=$4 status left word measured
	use_binary || fail "$n" "bonito does not build" "$target"
	mkdir -p "$GATE_TMP/t" || exit 2
	TMPDIR="$GATE_TMP/t" BONITO_GATE_RESULT="$GATE_TMP/result" \
		go test ./test/gate -run "^$name\$" -count=1 -timeout "$limit" -v
	status=$?
	left=$(mounts)
	detach
	[ -z "$left" ] || fail "$n" "the run left a mount behind: $left" "$target"
	[ -s "$GATE_TMP/result" ] || fail "$n" "nothing was measured, see above" "$target"
	IFS=$(printf '\t') read -r word measured <"$GATE_TMP/result"
	[ "$status" -eq 0 ] || fail "$n" "$measured (the test failed, see above)" "$target"
	case $word in
	pass) pass "$n" "$measured" "$target" ;;
	skip) result "$n" 77 "$measured" "$target" ;;
	*) fail "$n" "$measured" "$target" ;;
	esac
}
