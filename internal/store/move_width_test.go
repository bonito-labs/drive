package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// A wide folder can hide one very deep branch. Fill the rest of the drive
// with either a few or many directories, without changing that branch.
func TestWideMoveKeepsDeepPaths(t *testing.T) {
	for _, others := range []int{32, 1200} {
		t.Run(fmt.Sprintf("%d-other-folders", others), func(t *testing.T) {
			_, d := person(t, fresh(t))
			var ops []api.Op
			for i := range 300 {
				ops = append(ops, put(fmt.Sprintf("a/item%d", i), &api.Content{Size: 1, Inline: []byte("v")}))
			}
			for i := range others {
				ops = append(ops, api.Op{Kind: api.OpMkdir, Path: fmt.Sprintf("other/%d/sub", i)})
			}
			for len(ops) > 0 {
				n := min(len(ops), api.MaxOps)
				must(t, commitOps(d, ops[:n]...))
				ops = ops[n:]
			}
			dir := strings.Repeat("é", 127) + "x"
			suffix := strings.Repeat("/"+dir, 15) + "/" + strings.Repeat("z", 253)
			file := putFile(t, d, "a"+suffix, "deep", 0)
			move(t, d, "a", "e\u0301")
			check := func(path string) {
				t.Helper()
				e, err := d.Stat(bg, path)
				must(t, err)
				if e.ID != file.ID || e.Rev != file.Rev {
					t.Fatal("move changed descendant identity")
				}
			}
			check("é" + suffix) // 4096 bytes after normalization
			outer, err := d.Stat(bg, "é")
			must(t, err)
			grow := api.Op{Kind: api.OpMove, ID: outer.ID, Base: outer.Rev, To: "éx"}
			if err := commitOps(d, grow); api.CodeOf(err) != api.CodeBadName {
				t.Fatalf("4097-byte descendant: %v", err)
			}
			check("é" + suffix)

			// Moving the branch away in the same commit makes the change fit.
			branch, err := d.Stat(bg, "é/"+dir)
			must(t, err)
			must(t, commitOps(d, grow, api.Op{Kind: api.OpMove, ID: branch.ID, Base: branch.Rev, To: "out"}))
			outside := "out" + strings.TrimPrefix(suffix, "/"+dir)
			check(outside)
			move(t, d, "éx", "expanded")
			check(outside)
		})
	}
}
