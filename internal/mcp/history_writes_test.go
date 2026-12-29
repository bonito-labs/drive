package mcp

import (
	"fmt"
	"strings"
	"testing"
)

func TestFileHistoryShowsEachCommitDiffOnce(t *testing.T) {
	d, a := pair(t)
	for i := range maxShownCommits - 1 {
		put(t, d, "plan.md", fmt.Sprintf("step %d\n", i))
	}
	a.ok("read", in{"path": "plan.md"})
	a.ok("change", in{"changes": []in{
		{"action": "write", "path": "plan.md", "content": "draft\n"},
		{"action": "edit", "path": "plan.md", "old_text": "draft", "new_text": "reviewed"},
		{"action": "write", "path": "plan.md", "content": "ok\n"},
	}})
	want(t, content(t, d, "plan.md"), "ok\n")
	wrote := fmt.Sprintf("wrote plan.md, rev %d, ", maxShownCommits)
	got := a.ok("history", in{"path": "plan.md", "limit": 1}, wrote+"3 B", wrote+"9 B", wrote+"6 B")
	want(t, strings.Count(got, wrote), 3)
	want(t, strings.Count(got, "1 now\tok"), 1)
	want(t, strings.Count(got, "1 was\t"), 1)
	want(t, strings.Index(got, "1 now\tok") < strings.Index(got, wrote+"9 B"), true)

	// The three operations consume one slot in the preview budget.
	got = a.ok("history", in{"path": "plan.md"}, "1 now\tstep 0")
	want(t, strings.Count(got, " now\t"), maxShownCommits)
}

func TestFileHistoryKeepsTheMoveWithoutRepeatingTheDiff(t *testing.T) {
	d, a := pair(t)
	put(t, d, "plan.md", "draft\n")
	a.ok("change", in{"changes": []in{
		{"action": "move", "path": "plan.md", "to": "final.md"},
		{"action": "edit", "path": "final.md", "old_text": "draft", "new_text": "ready"},
	}})
	got := a.ok("history", in{"path": "final.md"}, "moved plan.md to final.md", "wrote final.md", "1 was\tdraft")
	want(t, strings.Count(got, "1 now\tready"), 1)
}
