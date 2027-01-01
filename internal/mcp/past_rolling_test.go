package mcp

import "testing"

func TestHistoryStaleRejectsIgnoredFilters(t *testing.T) {
	_, a := pair(t)
	for _, args := range []in{
		{"session": "me"},
		{"before": 2},
		{"limit": 1},
	} {
		args["stale"] = true
		a.refused("history", args, "only stale and an optional folder path")
	}
	a.ok("history", in{"stale": true}, "No recorded inputs")
}
