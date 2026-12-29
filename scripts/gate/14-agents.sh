#!/bin/bash
. "$(dirname "$0")/lib.sh"
T="Claude Code and Codex each finish real file tasks through MCP and through the mount"
need 14 "$T" serve mcp mount
# Real agents work on the accounts of whoever runs this, and that costs money.
agents=${BONITO_GATE_AGENTS:-}
[ -n "$agents" ] || skip 14 "real agents cost money: set BONITO_GATE_AGENTS=1 to run every task through both, both ways, or to claude or codex for one of them" "$T"
[ "$agents" = 1 ] && agents="claude codex"
measured="" stopped="" bad=0
for agent in $agents; do
	command -v $agent >/dev/null || fail 14 "$agent is not installed" "$T"
	for way in mcp mount; do
		out="$GATE_TMP/$agent-$way.jsonl"
		go run ./internal/mcp/evals/run -agent $agent -way $way -bin "$BONITO_BIN" -out "$out"
		ran=$?
		blocked=$(grep -c '"blocked":true' "$out")
		[ "$ran" -eq 0 ] || [ "$blocked" -gt 0 ] || fail 14 "the $agent $way run broke off" "$T"
		all=$(grep -vc '"blocked":true' "$out")
		ok=$(grep -v '"blocked":true' "$out" | grep -c '"ok":true')
		lost=$(grep -v '"blocked":true' "$out" | grep -v '"ok":true' | sed 's/.*"task":"\([^"]*\)".*/\1/' | tr '\n' ' ')
		[ "$ok" -eq "$all" ] && [ $((all + blocked)) -gt 0 ] || bad=1
		measured="$measured${measured:+; }$agent by $way $ok of $all${lost:+ (not ${lost% })}"
		# A limit ends the run too. What failed before it still counts.
		[ "$blocked" -eq 0 ] || { stopped="$stopped; a sign-in or a limit stopped $agent" && break; }
	done
done
# Codex does not say what a run costs.
cost=$(cat "$GATE_TMP"/*.jsonl | sed -n 's/.*"cost_usd":\([0-9.]*\).*/\1/p' | awk '{ s += $1 } END { printf "%.2f", s }')
measured="$measured; Claude cost $cost dollars"
for agent in claude codex; do
	case " $agents " in *" $agent "*) ;; *) stopped="$stopped; $agent not run" ;; esac
done
measured="$measured$stopped"
[ $bad -eq 0 ] || fail 14 "$measured" "$T"
[ -z "$stopped" ] || skip 14 "$measured" "$T"
pass 14 "$measured" "$T"
