#!/bin/bash
. "$(dirname "$0")/lib.sh"
T="someone new finishes the quickstart without help; errors say what to do next"
use_binary || fail 13 "bonito does not build" "$T"
lacking=$(missing up mkdir connect put cat history disconnect unmount down)
[ -z "$lacking" ] || fail 13 "the local walkthrough needs commands missing from bonito help: $lacking" "$T"
home=$(mkdir -p "$GATE_TMP/new" && cd "$GATE_TMP/new" && pwd -P) || exit 2
# A kept address makes bonito up take a free port, with the command as written.
case $(uname) in Darwin) data="$home/Library/Application Support/bonito/server" ;; *) data="$home/.config/bonito/server" ;; esac
mkdir -p "$data" && echo 127.0.0.1:0 >"$data/listen" || exit 2

# Exercise the local source build, never the release download or deployment
# steps. Gate 2 checks invitations and drivecheck.py runs the Python example.
# Supply the two files where the walkthrough asks the reader to use an agent.
awk '
	/^## / { on = $0 == "## Try locally" }
	/^```/ { code = on && $0 == "```sh"; next }
	!code || /^curl / || /^bonito invite/ || /^python3 / { next }
	/^bonito cat handoff\/plan.md$/ {
		print "echo Research | bonito put - handoff/ideas.md"
		print "echo Plan | bonito put - handoff/plan.md"
	}
	{ print }
' README.md | sed -E 's/^bonito (dis)?connect [a-z]*/& --yes/' >"$GATE_TMP/steps.sh"
steps=$(grep -c . "$GATE_TMP/steps.sh")
for step in "go build" "bonito up" "bonito mkdir" "bonito connect" "bonito put" "bonito cat" "bonito history" "bonito disconnect" "bonito unmount" "bonito down"; do
	grep -q "$step" "$GATE_TMP/steps.sh" || fail 13 "the quickstart has no \"$step\"" "$T"
done
# Allow the mount to catch up before verifying the two writes in history.
sed -i.bak 's/^bonito history$/sleep 3; bonito history | tee "$HOME\/history"/' "$GATE_TMP/steps.sh"

run() {
	env -i PATH="$PATH" HOME="$home" TMPDIR="$GATE_TMP" LANG=C.UTF-8 BONITO_NOBROWSE=1 \
		GOPATH="$(go env GOPATH)" GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" "$@"
}
trap 'run "$home/.local/bin/bonito" down >/dev/null 2>&1; finish' EXIT
start=$(date +%s)
run sh -ex "$GATE_TMP/steps.sh" </dev/null || fail 13 "a command of the README quickstart fails, see above" "$T"
took=$(($(date +%s) - start))
[ -f "$data/bonito.db" ] || fail 13 "the server did not use the folder the test prepared, so its port was not isolated" "$T"
grep -q plan.md "$home/history" || fail 13 "the history does not list plan.md" "$T"
[ -z "$(mounts)" ] || fail 13 "the folder is still there after the last step" "$T"
measured="$steps local quickstart steps including fixture writes passed in ${took}s"

# 13-newcomers.txt holds a line for everyone who did the quickstart with nothing but
# the README: the sum of the text they had, the date, who, and "ok" or what the
# text led them into. A changed text has to be read again.
text=$(awk '/^## /{on = $0 == "## Quickstart" || $0 == "## Try locally"} on' README.md | cksum | tr ' ' -)
people=$(grep -c "^$text [0-9-]* person ok\$" scripts/gate/13-newcomers.txt)
agents=$(grep -c "^$text [0-9-]* agent ok\$" scripts/gate/13-newcomers.txt)
lost=$(grep "^$text " scripts/gate/13-newcomers.txt | grep -vc " ok\$")
[ "$lost" -eq 0 ] || fail 13 "$measured, but the text led $lost of its readers wrong, see scripts/gate/13-newcomers.txt" "$T"
[ "$people" -gt 0 ] && pass 13 "$measured; $people new to it finished it without a wrong turn" "$T"
[ "$agents" -ge 3 ] && pass 13 "$measured; finished without a wrong turn by $agents agents, no person yet" "$T"
skip 13 "$measured, but only $agents agents and no person tried this text" "$T"
