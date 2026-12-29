#!/bin/bash
. "$(dirname "$0")/lib.sh"
T="git, vim, VS Code, Finder copy, ffmpeg, ripgrep, npm install and SQLite work in a mount"
need 8 "$T" serve mount unmount
case $(uname -s) in
Darwin) [ -x /sbin/mount_nfs ] || skip 8 "this Mac has no mount_nfs" "$T" ;;
Linux) [ -w /dev/fuse ] || skip 8 "no /dev/fuse to mount with" "$T" ;;
*) skip 8 "no mount on $(uname -s)" "$T" ;;
esac

work=$(mkdir "$GATE_TMP/t" && cd "$GATE_TMP/t" && pwd -P) || exit 2
set -- -apps.gate -apps.summary "$GATE_TMP/summary"
[ -z "${BONITO_APPS_FINDER:-}" ] || set -- "$@" -apps.finder
[ -z "${BONITO_APPS_BASELINE:-}" ] || set -- "$@" -apps.baseline "$BONITO_APPS_BASELINE"
[ -z "${BONITO_APPS_JSON:-}" ] || set -- "$@" -apps.json "$BONITO_APPS_JSON"
TMPDIR="$work" go test ./test/apps -run '^TestGate$' -count=1 -timeout 45m -v "$@"
status=$?

left=$(mounts)
detach
[ -z "$left" ] || fail 8 "the run left a mount behind: $left" "$T"
[ -s "$GATE_TMP/summary" ] || fail 8 "the mount could not be checked, see above" "$T"
measured=$(tr '\n' ';' <"$GATE_TMP/summary")
measured=${measured%;}
[ "$status" -eq 0 ] || fail 8 "$measured" "$T"
# The window of VS Code is not opened: its two ways of saving a file are tried.
measured="$measured; VS Code by its two save patterns"
case $measured in
*"not run: finder-copy;"*) skip 8 "$(printf %s "$measured" | sed 's/not run: finder-copy/Finder copy not tested/')" "$T" ;;
*"not run:"*) skip 8 "$measured" "$T" ;;
esac
pass 8 "$measured" "$T"
