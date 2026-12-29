package vfs

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/store"
)

// The server does not tell a mount of one folder all of a commit that is too
// much to tell. The mount lists its folder again and shows what is there.
func TestMountOfAFolderListsAgain(t *testing.T) {
	s, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	try := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	signed, err := s.Setup(bg, "Ada", "laptop")
	try(err)
	owner, err := s.Account(signed.Secret, "")
	try(err)
	info, err := owner.CreateDrive(bg, "team")
	try(err)
	all, err := owner.Open(bg, info.ID)
	try(err)
	at := func(p string) int64 {
		t.Helper()
		e, err := all.Stat(bg, p)
		try(err)
		return e.Rev
	}
	commit := func(ops ...api.Op) {
		t.Helper()
		_, err := all.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
		try(err)
	}
	put := func(p, text string, base int64) api.Op {
		m, err := api.Upload(bg, all, strings.NewReader(text))
		try(err)
		return api.Op{Kind: api.OpPut, Path: p, Base: base, Content: m}
	}
	commit(put("p/g/kept", "1", 0), put("p/g/edited", "2", 0), put("p/g/deleted", "3", 0), put("q/c0/seed", "4", 0))
	made, err := owner.CreateToken(bg, api.TokenRequest{Label: "narrow", Kind: api.AgentToken, Grants: []api.Grant{{Drive: info.ID, Folder: "p/g"}}})
	try(err)
	by, err := s.Account(made.Secret, "")
	try(err)
	in, err := by.Open(bg, info.ID)
	try(err)
	r := &rig{t: t, name: "narrow", dir: filepath.Join(t.TempDir(), "narrow"), drive: &flaky{name: "narrow", Drive: in}}
	r.open()
	t.Cleanup(func() { r.fs.Close() })
	r.waitRead("deleted", "3")

	// The chain of folders needs more passes over the commit than a story takes.
	const n = 21
	ops := []api.Op{
		put("p/g/edited", "22", at("p/g/edited")),
		{Kind: api.OpDelete, Path: "p/g/deleted", Base: at("p/g/deleted")},
		put("p/g/new", "5", 0),
		{Kind: api.OpMove, Path: "q/c0", To: "p/g/c0", Base: at("q/c0")},
	}
	for i := 1; i < n; i++ {
		inner := fmt.Sprintf("p/g/c%d/c%d", i-1, i)
		ops = append(ops, api.Op{Kind: api.OpMkdir, Path: inner}, api.Op{Kind: api.OpMove, Path: inner, To: fmt.Sprintf("p/g/c%d", i)})
	}
	for i := range n {
		ops = append(ops, api.Op{Kind: api.OpMove, Path: fmt.Sprintf("p/g/c%d", i), To: fmt.Sprintf("p/g/d%d", i)})
	}
	ops[len(ops)-n].Base = at("q/c0")
	commit(append(ops, api.Op{Kind: api.OpMove, Path: "p", To: "r", Base: at("p")})...)

	want := map[string]string{"kept": "1", "edited": "22", "new": "5", "d0/seed": "4"}
	for i := range n {
		want[fmt.Sprintf("d%d/", i)] = ""
	}
	r.waitRead("new", "5")
	r.waitFor("the prefix r/g", func() bool {
		r.fs.mu.Lock()
		defer r.fs.mu.Unlock()
		return r.fs.prefix == "r/g"
	})
	equal(t, "mounted", r.tree(), want)
}
