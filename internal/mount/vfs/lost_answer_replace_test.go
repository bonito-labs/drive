package vfs

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestReplaceNewFileAfterLostAnswer(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.drive.ops = func(req api.CommitRequest) {
		if _, err := a.drive.Drive.Commit(bg, req); err != nil {
			t.Error(err)
		}
		a.drive.down.Store(true)
	}
	a.do(a.save("notes.txt", "first"))
	a.waitFor("the first commit to reach the server", a.drive.down.Load)
	a.crash()
	a.drive.ops = nil
	a.open()
	a.do(a.save("notes.txt.tmp", "second"))
	a.do(a.move("notes.txt.tmp", "notes.txt"))
	a.drive.down.Store(false)
	a.flush()
	want := map[string]string{"notes.txt": "second"}
	equal(t, "server", server(t, m), want)
	equal(t, "mount", a.tree(), want)
	if got := kinds(history(t, m, "notes.txt")); got != "put put" {
		t.Errorf("history: %s", got)
	}
}
