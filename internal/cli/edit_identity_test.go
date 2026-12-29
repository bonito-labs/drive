package cli

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestEditKeepsTheFileItRead(t *testing.T) {
	const path = "cur/x.txt"
	put := func(path string) api.Op {
		return api.Op{Kind: api.OpPut, Path: path, Content: &api.Content{Size: 3, Inline: []byte("old")}}
	}
	for _, test := range []struct {
		name   string
		change func(fileIDRig)
	}{
		{"deleted", func(r fileIDRig) { r.remove(path) }},
		{"renamed and replaced", func(r fileIDRig) {
			r.rename(path, "away")
			r.write(path, "old")
		}},
		// Both files have the same text and revision, even after the folders move.
		{"folders swapped", func(r fileIDRig) { r.swap() }},
		{"first edit conflicts and second file replaced", func(r fileIDRig) {
			r.write("peer", "their old line")
			r.remove(path)
			r.write(path, "old")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
				r.ops(put(path), put("b/x.txt"), put("peer"))
				var want string
				var seq int64
				r.watch.race = func() {
					r.watch.race = nil
					test.change(r)
					want, seq = r.files(), r.seq()
				}
				batch := `[{"path":"peer","old":"old","new":"new"},{"path":"cur/x.txt","old":"old","new":"new"}]`
				status, out, msg := r.cli(batch, "edit", "--json-edits", "-")
				if status != ExitConflict || out != "" || r.seq() != seq || r.files() != want {
					t.Errorf("edit: %d %q %q, files %q at %d, want %q at %d", status, out, msg, r.files(), r.seq(), want, seq)
				}
			})
		})
	}
}
