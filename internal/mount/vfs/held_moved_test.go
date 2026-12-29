package vfs

import (
	"context"
	"fmt"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	srv "github.com/bonito-labs/drive/internal/server"
)

// The owner moves a file whose edit waits for a person to a name that a file not
// sent yet has here. Sorting that out must not ask for the held edit again.
func TestHeldEditMovedOntoUnsentFile(t *testing.T) {
	for _, kind := range []string{"file", "parent"} {
		for _, approve := range []bool{false, true} {
			for _, restart := range []bool{false, true} {
				for _, early := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s,approve=%t,restart=%t,decidedFirst=%t", kind, approve, restart, early), func(t *testing.T) {
						path, moved, from, to, local := "notes.txt", "moved.txt", "notes.txt", "moved.txt", "moved.txt"
						if kind != "file" {
							path, moved, from, to, local = "dir/notes.txt", "new/notes.txt", "dir", "new", "new/mine.txt"
						}
						must := func(err error) {
							t.Helper()
							if err != nil {
								t.Fatal(err)
							}
						}
						s, err := srv.New(srv.Config{Data: t.TempDir(), Name: "test"})
						must(err)
						web := httptest.NewServer(s)
						t.Cleanup(func() { s.Close(); web.Close() })
						boss, err := s.Store.Setup(bg, "Owner", "setup")
						must(err)
						account := client.New(client.Config{URL: web.URL, Token: boss.Secret})
						team, err := account.CreateDrive(bg, "team")
						must(err)
						owner, err := account.Open(bg, team.ID)
						must(err)
						ada := actor("ada")
						_, err = s.Store.AddUser(bg, api.User{ID: ada.User, Name: ada.Name})
						must(err)
						must(account.SetMember(bg, team.ID, ada.User, api.Editor))
						token, err := s.Store.Issue(bg, ada.User, api.TokenRequest{Label: ada.Label, Kind: api.AgentToken})
						must(err)
						made, err := owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: path, Content: &api.Content{Size: 4, Inline: []byte("seed")}}}})
						must(err)
						seed := made.Results[0].Entry
						_, err = owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "other.txt", Content: &api.Content{Size: 4, Inline: []byte("keep")}}}})
						must(err)
						_, err = owner.SetRules(bg, api.Rules{Rules: []api.Rule{{ID: "own", What: []api.Act{api.ActEdit}, Effect: api.RuleHold}}})
						must(err)
						d, err := client.New(client.Config{URL: web.URL, Token: token.Secret, Session: "writer"}).Open(bg, team.ID)
						must(err)
						line := &flaky{Drive: d}
						w := &rig{t: t, name: "writer", dir: t.TempDir(), drive: line}
						open := func() {
							t.Helper()
							w.fs, err = Open(bg, Options{Drive: w.drive, Dir: w.dir, Session: w.name, Own: func(a api.Actor) bool { return a.User == ada.User && a.Label == ada.Label }})
							must(err)
						}
						shut := func() {
							if w.fs != nil {
								must(w.fs.Close())
								w.fs = nil
							}
						}
						open()
						t.Cleanup(shut)
						waiting := func() (ids []string) {
							t.Helper()
							list, err := owner.Holds(bg)
							must(err)
							for _, h := range list {
								ids = append(ids, h.ID)
							}
							return ids
						}
						ask := func(p, text string) string {
							t.Helper()
							before := waiting()
							must(w.save(p, text))
							var id string
							w.waitFor("request for a person", func() bool {
								for _, h := range waiting() {
									if !slices.Contains(before, h) {
										id = h
									}
								}
								return id != "" && w.held(p) == id
							})
							w.fs.order.Lock() // the sender takes back what it asked before
							w.fs.order.Unlock()
							return id
						}
						decide := func(id string, approve bool) {
							t.Helper()
							h, err := owner.Held(bg, id)
							must(err)
							res, err := owner.SettleHold(bg, id, approve, h.Mark)
							must(err)
							if approve && res.Applied != 1 {
								t.Fatalf("approval did %+v", res)
							}
						}
						w.waitFor("the drive", w.fs.current.Load)
						first, second := ask(path, "B"), ask("other.txt", "O")
						line.down.Store(true)
						if kind == "parent" {
							must(w.mkdir("new"))
						}
						must(w.save(local, "L"))
						if restart {
							shut()
						}
						list, err := owner.List(bg, api.ListOptions{Recursive: true})
						must(err)
						for _, e := range list.Entries {
							if e.Path == from {
								_, err = owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: to}}})
								must(err)
							}
						}
						if early {
							decide(first, approve)
							decide(second, false)
						}
						line.down.Store(false)
						if restart {
							open()
						}
						settle := func() {
							t.Helper()
							must(w.fs.catchUp(bg))
							w.fs.checkHeld(bg)
							ctx, cancel := context.WithTimeout(bg, 5*time.Second)
							defer cancel()
							w.fs.Flush(ctx)
							must(ctx.Err())
							must(w.fs.catchUp(bg))
							w.fs.checkHeld(bg)
							w.fs.Flush(ctx)
						}
						settle()
						settle()
						if !early {
							if ids := waiting(); len(ids) != 2 || !slices.Contains(ids, first) || !slices.Contains(ids, second) {
								t.Fatalf("after reconnect, waiting %v want %s and %s", ids, first, second)
							}
							decide(first, approve)
							decide(second, false)
							settle()
						}
						for range 2 {
							if ids := waiting(); len(ids) != 0 {
								t.Fatalf("asked again without a save: %v; tree %q status %+v", ids, w.tree(), w.fs.Status())
							}
							shut()
							open()
							w.waitFor("the drive", w.fs.current.Load)
							settle()
						}
						page, err := owner.List(bg, api.ListOptions{Recursive: true})
						must(err)
						remote := "seed"
						if approve {
							remote = "B"
						}
						copies := 0
						for _, e := range page.Entries {
							if e.Kind == api.Folder {
								continue
							}
							_, data, err := api.ReadFile(bg, owner, e.ID, e.Rev, 1024)
							must(err)
							switch {
							case e.ID == seed.ID && e.Path == moved && string(data) == remote:
							case e.Path == "other.txt" && string(data) == "keep":
							case e.ID != seed.ID && string(data) == "L":
								copies++
							default:
								t.Errorf("drive has %s %q %s", e.Path, data, e.ID)
							}
						}
						st := w.fs.Status()
						want := 2
						if approve {
							want = 1
						}
						if got, err := w.read(moved); got != "B" || copies != 1 || st.Unsent != want {
							t.Errorf("here %q %v, %d copies, %+v, tree %q", got, err, copies, st, w.tree())
						}
						if got, err := w.read("other.txt"); got != "O" {
							t.Errorf("other.txt is %q %v here", got, err)
						}
						if t.Failed() {
							t.FailNow()
						}
						// A real save asks once, for the same file.
						third := ask(moved, "C")
						h, err := owner.Held(bg, third)
						must(err)
						if ids := waiting(); len(ids) != 1 || len(h.Commits) != 1 || len(h.Commits[0].Ops) != 1 || h.Commits[0].Ops[0].ID != seed.ID || string(h.Commits[0].Ops[0].Content.Inline) != "C" {
							t.Fatalf("later save: %v wait, asks %+v", ids, h.Commits)
						}
					})
				}
			}
		}
	}
}
