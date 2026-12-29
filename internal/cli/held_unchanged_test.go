package cli

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// A request can include work that is already done. Only the new note is added.
func TestApprovalShowsWhatIsAlreadyThere(t *testing.T) {
	for _, tc := range []struct{ name, line string }{
		{"copy", "Make a conflict copy beside team/cur/x.txt if needed."},
		{"folder", "Leave team/new unchanged."},
		{"move", "Leave team/cur/y.txt unchanged."},
		{"restore", "Leave team/cur/x.txt unchanged."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPreviewRig(t)
			robot := r.robot("")
			e, err := robot.Stat(t.Context(), "team/cur/x.txt")
			if err != nil {
				t.Fatal(err)
			}
			var op api.Op
			switch tc.name {
			case "copy":
				r.write(e.Path, "person\n")
				op = previewPut(e.Path, "mine\n")
				op.ID, op.Base, op.OnConflict = e.ID, e.Rev, api.Copy
				if _, err := robot.Commit(t.Context(), api.CommitRequest{Key: "first", Ops: []api.Op{op}}); err != nil {
					t.Fatal(err)
				}
			case "folder":
				op = api.Op{Kind: api.OpMkdir, Path: "team/new"}
			case "move":
				op = api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: "team/cur/y.txt"}
			case "restore":
				op = api.Op{Kind: api.OpRestore, ID: e.ID, Base: e.Rev}
			}
			r.askFirst()
			if _, err := robot.Commit(t.Context(), api.CommitRequest{Key: "ask", Ops: []api.Op{op, previewPut("note.txt", "note\n")}}); api.CodeOf(err) != api.CodeHeld {
				t.Fatal(err)
			}
			holds, err := r.seed.Holds(t.Context())
			if err != nil || len(holds) != 1 {
				t.Fatal(holds, err)
			}
			switch tc.name {
			case "folder":
				r.ops(op)
			case "move":
				r.rename(e.Path, op.To)
			}
			before := r.files()
			detail, shown := r.show(holds[0].ID)
			if !strings.Contains(shown, tc.line) || !strings.Contains(shown, "Make note.txt") {
				t.Errorf("want %q and the new note in %s", tc.line, shown)
			}
			done, err := r.seed.SettleHold(t.Context(), holds[0].ID, true, detail.Mark)
			if err != nil || done.Applied != 1 || r.files() != "note.txt=note, "+before {
				t.Errorf("approval: %+v %v, before %s, after %s", done, err, before, r.files())
			}
		})
	}
}
