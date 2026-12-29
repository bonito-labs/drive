package vfs

import (
	"maps"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/store"
)

// A mount of one folder lists again when that folder is renamed. A new file
// whose first save got there without an answer is in that listing. The next
// save belongs to it. A file with the same bytes that someone else made is
// another one, also when a save from here was on its way.
func TestListAgainAfterLostAnswer(t *testing.T) {
	for _, first := range []string{"arrived", "did not arrive", "was not sent"} {
		sent := first == "arrived"
		t.Run(first, func(t *testing.T) {
			s, err := store.Open(t.TempDir(), store.Options{})
			try := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			try(err)
			t.Cleanup(func() { s.Close() })
			signed, err := s.Setup(bg, "Ada", "laptop")
			try(err)
			owner, err := s.Account(signed.Secret, "")
			try(err)
			info, err := owner.CreateDrive(bg, "team")
			try(err)
			all, err := owner.Open(bg, info.ID)
			try(err)
			commit := func(op api.Op) {
				t.Helper()
				_, err := all.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}})
				try(err)
			}
			commit(api.Op{Kind: api.OpMkdir, Path: "cur"})
			made, err := owner.CreateToken(bg, api.TokenRequest{Label: "narrow", Kind: api.AgentToken, Grants: []api.Grant{{Drive: info.ID, Folder: "cur", Write: true}}})
			try(err)
			by, err := s.Account(made.Secret, "")
			try(err)
			in, err := by.Open(bg, info.ID)
			try(err)
			r := &rig{t: t, name: "narrow", dir: filepath.Join(t.TempDir(), "narrow"), drive: &flaky{name: "narrow", Drive: in}}
			open := func() {
				t.Helper()
				r.fs, err = Open(bg, Options{Drive: r.drive, Dir: r.dir, Own: func(by api.Actor) bool { return by.Label == "narrow" }})
				try(err)
			}
			open()
			t.Cleanup(func() { r.fs.Close() })

			switch first {
			case "arrived":
				r.drive.ops = func(req api.CommitRequest) {
					if _, err := in.Commit(bg, req); err != nil {
						t.Error(err)
					}
					r.drive.down.Store(true)
				}
				r.do(r.save("new.txt", "first\n"))
				r.waitFor("the first save to reach the server", r.drive.down.Load)
				r.crash()
			case "did not arrive":
				r.drive.hold = make(chan struct{})
				r.do(r.save("new.txt", "first\n"))
				r.waitFor("a commit on its way", func() bool { return r.drive.held.Load() > 0 })
				r.crash()
				r.drive.hold = nil
			default:
				r.drive.partition(true)
				r.do(r.save("new.txt", "first\n"))
				r.do(r.fs.journal.flush(false))
				r.crash()
			}
			if !sent {
				commit(api.Op{Kind: api.OpPut, Path: "cur/new.txt", Content: &api.Content{Size: 6, Inline: []byte("first\n")}})
			}
			r.drive.ops = nil
			r.drive.partition(true)
			dir, err := all.Stat(bg, "cur")
			try(err)
			file, err := all.Stat(bg, "cur/new.txt")
			try(err)
			commit(api.Op{Kind: api.OpMove, ID: dir.ID, Base: dir.Rev, To: "old"})
			open()
			r.do(r.save("new.txt", "first\nsecond\n"))
			r.drive.partition(false)
			r.flush()

			got := r.tree()
			want := map[string]string{"new.txt": "first\nsecond\n"}
			if !sent {
				want["new.txt"] = "first\n"
				for p := range got {
					if strings.HasPrefix(p, "new (conflict") {
						want[p] = "first\nsecond\n"
					}
				}
				if len(want) != 2 {
					t.Error("the unsent file was taken for one that someone else made")
				}
			}
			if !maps.Equal(got, want) {
				t.Errorf("mount: %q, want %q", got, want)
			}
			if e, err := all.Stat(bg, "old/new.txt"); err != nil || e.ID != file.ID {
				t.Errorf("old/new.txt is %s, want %s: %v", e.ID, file.ID, err)
			}
		})
	}
}
