package vfs

import (
	"errors"
	"slices"
	"syscall"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// Git runs what the config of a repository names, and takes any folder with
// HEAD, objects and refs for one.
func TestNoFolderIsARepository(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	bob := m.Open(apitest.Grant{Actor: actor("bob")})
	key := 0
	commit := func(ops ...api.Op) {
		t.Helper()
		key++
		for i := range ops {
			if ops[i].Kind == api.OpPut {
				ops[i].Content = &api.Content{Size: 1, Inline: []byte("x")}
			}
		}
		if _, err := bob.Commit(bg, api.CommitRequest{Key: string(rune('a' + key)), Ops: ops}); err != nil {
			t.Fatal(err)
		}
	}
	a := newRig(t, m, "ada")
	names := func(dir string, want ...string) {
		t.Helper()
		a.waitFor("the names in "+dir, func() bool {
			var got []string
			for p := range a.tree() {
				if d, name := splitPath(p); d == dir && name != "" {
					got = append(got, name)
				}
			}
			slices.Sort(got)
			return slices.Equal(got, want)
		})
	}
	commit(api.Op{Kind: api.OpMkdir, Path: "d"}, api.Op{Kind: api.OpPut, Path: "d/HEAD"}, api.Op{Kind: api.OpPut, Path: "d/config"})
	names("d", "HEAD", "config")
	open, err := a.walk("d/HEAD")
	a.do(err)

	commit(api.Op{Kind: api.OpPut, Path: "d/Objects"}, api.Op{Kind: api.OpPut, Path: "d/refs"})
	names("d", "Objects", "config", "refs")
	for _, name := range []string{"HEAD", "head"} {
		if _, err := a.walk("d/" + name); !errors.Is(err, syscall.ENOENT) {
			t.Errorf("%s is there: %v", name, err)
		}
	}
	if _, err := a.fs.Getattr(bg, open); !errors.Is(err, syscall.ESTALE) {
		t.Errorf("who looked it up before still has it: %v", err)
	}
	if got := a.fs.Status().Hidden; !slices.Equal(got, []string{"d/HEAD"}) {
		t.Errorf("status names %q", got)
	}
	if err := a.save("d/HEAD", "mine"); !errors.Is(err, syscall.EPERM) {
		t.Errorf("made another HEAD: %v", err)
	}
	// Not shown is not deleted.
	a.do(a.remove("d/config"))
	a.do(a.remove("d/refs"))
	names("d", "HEAD", "Objects")
	a.do(a.save("d/refs2", "x"))
	if err := a.move("d/refs2", "d/refs"); !errors.Is(err, syscall.EPERM) {
		t.Errorf("a rename made a repository: %v", err)
	}
	a.flush()
	if got := server(t, m); got["d/HEAD"] != "x" {
		t.Errorf("the server lost HEAD: %q", got)
	}
	if err := a.fs.Rmdir(bg, 1, "d"); !errors.Is(err, syscall.ENOTEMPTY) {
		t.Errorf("removed a folder that is not empty: %v", err)
	}

	// As git init --bare does it, and the other way that git knows.
	a.do(a.mkdir("bare"))
	a.do(a.mkdir("bare/refs"))
	a.do(a.mkdir("bare/objects"))
	a.do(a.save("bare/HEAD.lock", "ref"))
	if err := a.move("bare/HEAD.lock", "bare/HEAD"); !errors.Is(err, syscall.EPERM) {
		t.Errorf("git init --bare works: %v", err)
	}
	a.do(a.mkdir("tree"))
	a.do(a.save("tree/HEAD", "ref"))
	tree, err := a.walk("tree")
	a.do(err)
	if _, err := a.fs.Create(bg, tree, "commondir", 0o644, false); !errors.Is(err, syscall.EPERM) {
		t.Errorf("made a linked worktree: %v", err)
	}

	commit(api.Op{Kind: api.OpPut, Path: "d/refs"})
	names("d", "Objects", "refs", "refs2")
	a.crash()
	a.open()
	names("d", "Objects", "refs", "refs2")
	if got := a.fs.Status().Hidden; !slices.Equal(got, []string{"d/HEAD"}) {
		t.Errorf("status names %q after a restart", got)
	}
}
