package vfs

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// A journal from before the time of a sent file was kept does not have it. That
// is not the time zero, which files from an archive can have.
func TestLostAnswerInOldJournal(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	ada := actor("ada")
	line := &deaf{Drive: m.Open(apitest.Grant{Actor: ada}), on: true}
	r := &rig{t: t, name: "ada", dir: filepath.Join(t.TempDir(), "ada"), drive: &flaky{name: "ada", Drive: line}}
	open := func() {
		t.Helper()
		var err error
		r.fs, err = Open(bg, Options{Drive: r.drive, Dir: r.dir, Own: func(by api.Actor) bool { return by.User == ada.User }})
		r.do(err)
	}
	open()
	t.Cleanup(func() { r.fs.Close() })
	r.do(r.save("new.txt", "first\n"))
	r.waitFor("the first save to go out", func() bool { return line.asked.Load() != nil })
	r.crash()
	line.on = false
	db, err := sql.Open("sqlite", filepath.Join(r.dir, journalFile))
	r.do(err)
	_, err = db.Exec(`UPDATE nodes SET node = json_remove(node, '$.qt', '$.qs')`)
	r.do(err)
	r.do(db.Close())

	zero := time.Unix(0, 0)
	_, err = m.Open(apitest.Grant{Actor: ada}).Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{
		Kind: api.OpPut, Path: "new.txt", ModTime: &zero, Content: &api.Content{Size: 6, Inline: []byte("first\n")}}}})
	r.do(err)
	r.drive.down.Store(true)
	open()
	r.do(r.save("new.txt", "first\nsecond\n"))
	r.drive.partition(false)
	r.flush()

	got := server(t, m)
	want := map[string]string{"new.txt": "first\n"}
	for p := range got {
		if strings.HasPrefix(p, "new (conflict") {
			want[p] = "first\nsecond\n"
		}
	}
	if len(want) != 2 {
		t.Error("the next save went into a file that someone else made")
	}
	equal(t, "server", got, want)
	equal(t, "mount", r.tree(), want)
}
