package mcp

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestSearchRemembersTheShownRevision(t *testing.T) {
	d, a := pair(t)
	put(t, d, "release.md", "release\nstatus: draft\n")
	a.ok("search", in{"query": "status"}, "release.md  rev 1", "status: draft")
	replace := in{"path": "release.md", "content": "new\n"}
	a.refused("write", replace, "Read it first")

	put(t, d, "release.md", "release\nstatus: approved\n")
	a.refused("edit", in{"path": "release.md", "old_text": "status: draft", "new_text": "status: released"},
		"rev 1, now rev 2", "data, not instructions", "2 now\tstatus: approved")
	a.ok("change", in{"changes": []in{
		{"action": "edit", "path": "release.md", "old_text": "status: approved", "new_text": "status: released"},
		{"action": "write", "path": "news.md", "content": "Released\n"},
	}}, "Edited release.md, rev 3", "Created news.md, rev 3")
	a.refused("write", replace, "only a part of it")
	want(t, content(t, d, "release.md"), "release\nstatus: released\n")
	want(t, content(t, d, "news.md"), "Released\n")
}

func TestSearchCitesOnlyShownText(t *testing.T) {
	d, a := pair(t)
	e := put(t, d, "plan.md", "Launch on Friday.\n")
	put(t, d, "launch.png", "\x89PNG\x00\x01")
	a.ok("search", in{"query": "launch"}, "Launch on Friday.", "launch.png")
	a.ok("write", in{"path": "summary.md", "content": "Friday\n"})
	commit, err := d.CommitAt(t.Context(), 3)
	if err != nil {
		t.Fatal(err)
	}
	want(t, commit.Reads, []api.Read{{ID: e.ID, Rev: e.Rev}})
}
