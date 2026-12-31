package store

import (
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestRecentCommitTimes(t *testing.T) {
	t.Parallel()
	first := time.Unix(1_700_000_000, 123).UTC()
	c := &clock{at: first}
	s, _, d := owned(t, t.TempDir(), c.now)
	defer s.Close()
	save(t, d, "team/a", 0, text("a"))
	c.add(time.Minute)
	_, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		put("team/b", text("b")), put("team/c", text("c")),
	}})
	must(t, err)

	files, err := d.(*Drive).RecentFiles(bg, "team", "")
	must(t, err)
	if len(files) != 3 || files[0].Time != c.now() || files[1].Time != c.now() || files[2].Time != first {
		t.Fatalf("wrong commit times: %+v", files)
	}
}
