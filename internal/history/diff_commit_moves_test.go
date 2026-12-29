package history

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestDiffCommitCombinesMovesAndWrites(t *testing.T) {
	const row = "worker-2,done\n"
	put := func(n int) api.Op {
		data := bytes.Repeat([]byte(row), n)
		return api.Op{Kind: api.OpPut, Content: &api.Content{Size: int64(len(data)), Inline: data}}
	}
	move := func(to string) api.Op { return api.Op{Kind: api.OpMove, To: to} }
	for _, tc := range []struct {
		name, path string
		ops        []api.Op
	}{
		{"move then edit", "final.csv", []api.Op{move("final.csv"), put(2)}},
		{"edit then move", "final.csv", []api.Op{put(2), move("final.csv")}},
		{"two writes", "start.csv", []api.Op{put(3), put(2)}},
		{"two moves", "final.csv", []api.Op{move("tmp.csv"), put(3), put(2), move("final.csv")}},
		{"back at the start", "start.csv", []api.Op{move("tmp.csv"), put(2), move("start.csv")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDrive(t)
			one := d.write("start.csv", row)
			id := d.entry("start.csv").ID
			for i := range tc.ops {
				tc.ops[i].ID, tc.ops[i].Base = id, one
			}
			two := d.commit(tc.ops...)
			d.write(tc.path, "later\n")
			want, err := Diff(t.Context(), d, id, one, two)
			if err != nil || want.Path != tc.path || want.Added != 1 || want.Removed != 0 {
				t.Fatalf("explicit versions: %v %+v", err, want)
			}
			if tc.path != "start.csv" {
				want.Summary = "Moved from start.csv. " + want.Summary
			}
			got, err := DiffCommit(t.Context(), d, two)
			if err != nil || !reflect.DeepEqual(got, []FileDiff{want}) {
				t.Fatalf("commit: %v %+v, want %+v", err, got, want)
			}
		})
	}
}
