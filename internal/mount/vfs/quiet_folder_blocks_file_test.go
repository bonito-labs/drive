package vfs

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

func TestFileTakesPlaceOfFolderKeptForLocalFiles(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.mkdir("notes"))
	a.do(a.save("notes/doc", "doc"))
	b.waitRead("notes/doc", "doc")
	b.do(b.save("notes/.env", "SECRET=1"))

	a.do(a.remove("notes/doc"))
	a.do(a.fs.Rmdir(bg, fsys.Root, "notes"))
	a.flush()
	a.do(a.save("notes", "one file now"))
	a.flush()

	check := func() {
		t.Helper()
		b.waitRead("notes", "one file now")
		kept := 0
		for path, text := range b.tree() {
			if strings.HasPrefix(path, "notes (") && strings.HasSuffix(path, "/.env") && text == "SECRET=1" {
				kept++
			}
		}
		if kept != 1 {
			t.Errorf("the local-only file is there %d times: %q", kept, b.tree())
		}
	}
	check()
	b.do(b.fs.Close())
	b.open()
	check()
	b.flush()
	equal(t, "server", server(t, m), map[string]string{"notes": "one file now"})
}
