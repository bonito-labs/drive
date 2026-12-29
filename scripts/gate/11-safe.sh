#!/bin/bash
. "$(dirname "$0")/lib.sh"
T="threat model reviewed; a scoped token cannot see, infer or change anything outside its folder"
ls test/security/*_test.go >/dev/null 2>&1 || fail 11 "there are no tests in test/security" "$T"
out="$GATE_TMP/security.log"
go test -count=1 -v -timeout 30m ./test/security/... >"$out" 2>&1
status=$?
[ "$status" -eq 0 ] || { grep -vE '^ *(=== |--- PASS)' "$out" | tail -n 80 && fail 11 "the security tests fail" "$T"; }
passed=$(grep -cE '^ *--- PASS: ' "$out")
[ "$passed" -ge 100 ] || fail 11 "only $passed security checks ran" "$T"

# How bad each weakness is that the tests still allow, by the harm the threat
# model gives it. One that is not listed here fails the line until it is rated.
rating() {
	case $1 in
	MoveCannotMakeUnaddressablePaths | DraftDoesNotOpenThePast) echo LOW ;;
	# Gaps of the in-memory reference drive only. The same checks must pass
	# against the real server.
	MoveInHidesEarlierRevisions | ScopeThatIsAFileCannotWriteBesideIt | ErrorsNeverShowEntriesOutside | RenameAboveTheScopeIsReported) echo REFERENCE ;;
	*) echo UNRATED ;;
	esac
}

open="" high="" skipped=0
# A skipped test is named Test.../Check; the reference's own run is TestDriveMem.
for name in $(sed -n 's/^ *--- SKIP: \([^ ]*\) .*/\1/p' "$out" | sort -u); do
	skipped=$((skipped + 1))
	check=${name##*/}
	level=$(rating "$check")
	case $level:$name in
	REFERENCE:TestDriveMem/*) continue ;;
	# The same check skipped against the real server is a real gap.
	REFERENCE:*) level=HIGH ;;
	UNRATED:*) high="$high $name(unrated)" ;;
	esac
	[ "$level" = HIGH ] && high="$high $name"
	case " $open" in *" $check="*) ;; *) open="$open $check=$level" ;; esac
done
measured="$passed checks pass, $skipped skip; known open in the server:${open:- none}"
[ -z "$high" ] || fail 11 "$measured; open and high or unrated:$high" "$T"
# The review is kept outside the repository. Its first line is
# "commit HASH, verdict: pass" or "commit HASH, verdict: fail (why)".
review=${DRIVE_BUILD:-}/reports/review-threat-model.md
[ -f "$review" ] || skip 11 "$measured; no HIGH open; nobody has reviewed the threat model" "$T"
first=$(head -1 "$review")
case $first in
"commit "*", verdict: pass") pass 11 "$measured; no HIGH open; threat model at ${first%%,*} reviewed by an agent, no person yet" "$T" ;;
"commit "*", verdict: fail"*) fail 11 "$measured; the review of the threat model says: $first" "$T" ;;
esac
fail 11 "$measured; the review of the threat model does not say commit and verdict in its first line" "$T"
