#!/bin/bash
. "$(dirname "$0")/lib.sh"
T="backup, restore on a new machine, and upgrade from the previous build"
need 12 "$T" serve mount "admin backup" "admin restore" "admin verify"

# The first build whose data later ones open. Data of older ones is refused.
repo=${BONITO_GATE_REPO:-$ROOT}
old=${BONITO_GATE_OLD:-f34b762}
git -C "$repo" cat-file -e "$old^{commit}" 2>/dev/null || skip 12 "no older commit to upgrade from: set BONITO_GATE_REPO to a checkout with history" "$T"
use_binary || fail 12 "bonito does not build" "$T"
mkdir "$GATE_TMP/old" || exit 2
git -C "$repo" archive "$old" | tar -x -C "$GATE_TMP/old" || fail 12 "cannot read commit $old" "$T"
(cd "$GATE_TMP/old" && go build -o "$GATE_TMP/bonito-old" ./cmd/bonito) || fail 12 "commit $old does not build" "$T"
cmp -s "$GATE_TMP/bonito-old" "$BONITO_BIN" && fail 12 "the old build is the new one" "$T"
# A failed upgrade fails the line, after the backup has been measured too.
if sh packaging/test-upgrade.sh "$GATE_TMP/bonito-old" "$BONITO_BIN" >"$GATE_TMP/upgrade.log" 2>&1; then
	export BONITO_GATE_UPGRADE="upgrade from $old passed packaging/test-upgrade.sh"
else
	export BONITO_GATE_UPGRADE_FAILED="upgrade from $old: $(grep -m1 '^FAIL' "$GATE_TMP/upgrade.log"), $(grep -m1 -o 'error="[^"]*"' "$GATE_TMP/upgrade.log")"
fi
cat "$GATE_TMP/upgrade.log"
# A folder kept from the first frozen build, with drafts, holds, trash, tokens and links in it.
kept=$(go test -count=1 -v -run '^(TestDataOfVersion1|TestDataOfATestBuildIsRefused|TestLandedMigrations)$' ./internal/store 2>&1)
[ "$(printf '%s\n' "$kept" | grep -c '^--- PASS: ')" -eq 3 ] || { printf '%s\n' "$kept" && fail 12 "the data folder kept from the first frozen build does not open as it should" "$T"; }
gate_test 12 "$T" TestRecover 20m
