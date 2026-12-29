package vfs

import (
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// A script writes over files without a look at them. That makes copies only when
// someone else has just written there.
func TestBlindOverwrite(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	put := func(d api.Drive, path, text string) {
		t.Helper()
		_, err := d.Commit(bg, api.CommitRequest{Key: path + text, Ops: []api.Op{{
			Kind: api.OpPut, Path: path, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	a := newRig(t, m, "ada")
	a.fs.opt.Own = func(by api.Actor) bool { return by.User == "ada" }
	put(m.Open(apitest.Grant{Actor: actor("ada")}), "imported", "one")
	a.waitFor("the file", func() bool { return a.tree()["imported"] != "" || len(a.tree()) == 1 })
	a.do(a.save("imported", "two"))
	a.flush()
	equal(t, "a file of my own", server(t, m), map[string]string{"imported": "two"})

	put(m.Open(apitest.Grant{Actor: actor("bob")}), "report", "bob")
	a.waitFor("the file", func() bool { _, err := a.walk("report"); return err == nil })
	a.do(a.save("report", "ada 1"))
	a.flush()
	if got := server(t, m); len(got) != 3 || got["report"] != "bob" {
		t.Fatalf("over the new file of someone else: %q", got)
	}
	ino, err := a.walk("report")
	a.do(err)
	a.fs.mu.Lock()
	n := a.fs.nodes[ino]
	n.swapped = n.swapped.Add(-newTime - time.Second)
	a.fs.mu.Unlock()
	a.do(a.save("report", "ada 2"))
	a.flush()
	if got := server(t, m); len(got) != 3 || got["report"] != "ada 2" {
		t.Fatalf("some seconds later: %q", got)
	}
}
