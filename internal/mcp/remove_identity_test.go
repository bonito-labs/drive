package mcp

import "testing"

// A delete or move is for the file the agent read, not for another one that has
// taken its name since.
func TestDeleteAndMoveAfterFolderReplacement(t *testing.T) {
	const p = "live/order"
	for _, w := range twoWriters {
		t.Run(w.name, func(t *testing.T) {
			d, seen := w.open(t)
			made := commit(t, d, putOp(p, firstText), putOp("next/order", firstText))
			a := connect(t, seen)
			want(t, readID(t, a, in{"path": p}), made[0].Entry.ID)
			commit(t, d, moveOp("live", "old"), moveOp("next", "live"))

			a.refused("delete", in{"paths": []string{p}}, "old/order", "Read")
			a.refused("move", in{"from": p, "to": "done/order"}, "old/order", "Read")
			for _, last := range []in{{"action": "delete", "path": p}, {"action": "move", "path": p, "to": "done/order"}} {
				a.refused("change", in{"changes": []in{{"action": "write", "path": "note", "content": "x"}, last}}, "Change 2", "old/order", "Read")
			}
			want(t, content(t, d, "note"), "(not_found)")
			want(t, content(t, d, p), firstText)

			// Once read, the new file is the one that is meant.
			want(t, readID(t, a, in{"path": p}), made[1].Entry.ID)
			a.ok("move", in{"from": p, "to": "done/order"})
			a.ok("change", in{"changes": []in{
				{"action": "edit", "path": "done/order", "old_text": "matte", "new_text": "foil"},
				{"action": "move", "path": "done/order", "to": p},
				{"action": "delete", "path": p},
			}})
			want(t, content(t, d, p), "(not_found)")
			want(t, content(t, d, "old/order"), firstText)
		})
	}
}
