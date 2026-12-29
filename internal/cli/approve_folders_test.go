package cli

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// The same file can go alone, with its parent, or with only some of
// the folders under that parent. The trial knows even for ID-only ops.
func TestApproveDeletedFolders(t *testing.T) {
	const file = "notes/sub/memo"
	shown := api.HeldDetail{Hold: api.Hold{Reason: api.HeldDeletes}, Commits: []api.HeldCommit{{
		Ops: []api.Op{{Kind: api.OpDelete, Path: "notes"}, {Kind: api.OpDelete, ID: "other"}},
	}}}
	shown.Shows("mark", api.HoldResult{Applied: 1, Files: 1}, []string{file})
	render := func() string {
		t.Helper()
		var out strings.Builder
		if err := showHold(t.Context(), &out, nil, shown, "Drive", "bonito"); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	shown.Hold.Files = 4 // the queue count can be older than the trial
	shown.DeletedFolders = []string{"notes/empty", "notes/sub", "side\u200b"}
	if got := render(); !strings.Contains(got, "delete 1 file from Drive") || !strings.Contains(got, "  "+file+"\n") ||
		!strings.Contains(got, "  notes/empty\n  notes/sub\n  side<U+200B>\n") || strings.Contains(got, "  notes\n") || strings.Contains(got, "files more") {
		t.Errorf("partial: %s", got)
	}
	shown.DeletedFolders = []string{"notes"}
	shown.DeletedFoldersTruncated = true
	if got := render(); !strings.Contains(got, "  notes\n") || !strings.Contains(got, "More folders") {
		t.Errorf("truncated: %s", got)
	}
	// Missing fields on old servers do not prove which folders go.
	shown.DeletedFolders, shown.DeletedFoldersTruncated = nil, false
	shown.Commits[0].Outcomes = []api.Outcome{api.Applied, api.Applied}
	if got := render(); strings.Contains(got, "folder") || !strings.Contains(got, "  "+file+"\n") {
		t.Errorf("old: %s", got)
	}

	shown.Shows("mark", api.HoldResult{Applied: 1, Kept: 1}, nil)
	shown.DeletedFolders = []string{"notes/empty"}
	if got := render(); !strings.Contains(got, "  notes/empty\n") || strings.Contains(got, "delete 0 files") {
		t.Errorf("empty only: %s", got)
	}
	shown.Would = nil
	if got := render(); strings.Contains(got, "notes/empty") {
		t.Errorf("no deciding preview: %s", got)
	}
}
