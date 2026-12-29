package mcp

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/server"
)

const (
	readText = "finish: matte\n\nquantity: 400\n"
	nextText = "finish: matte\n\nquantity: 900\n"
	sentText = "finish: foil\n\nquantity: 400\n"
	bothText = "finish: foil\n\nquantity: 900\n"
)

var twoWriters = []struct {
	name string
	open func(t *testing.T) (person, writer api.Drive)
}{
	{"mem", func(t *testing.T) (api.Drive, api.Drive) {
		m := apitest.NewMem("test")
		return m.Open(ada), m.Open(bot)
	}},
	{"server", func(t *testing.T) (api.Drive, api.Drive) {
		s, err := server.New(server.Config{Data: t.TempDir(), Name: "test"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		d, token := owned(t, s)
		given := token("Bot")
		account, err := s.Account(given.token)
		if err != nil {
			t.Fatal(err)
		}
		w, err := account.Open(t.Context(), given.drive)
		if err != nil {
			t.Fatal(err)
		}
		return d, w
	}},
}

// The agent has an older rev, Ada has changed another line since, and one more
// thing happens between the look and the save.
func TestWriteFromAnOlderRevWhile(t *testing.T) {
	gone := api.Op{Kind: api.OpDelete, Path: "jobs/order.txt"}
	for _, on := range twoWriters {
		for _, tc := range []struct {
			name   string
			during func(t *testing.T, d api.Drive)
			says   string // in a refusal
			left   string // at the path, or nothing there
		}{
			{"nothing", func(*testing.T, api.Drive) {}, "", bothText},
			{"another line", func(t *testing.T, d api.Drive) {
				put(t, d, "jobs/order.txt", strings.Replace(nextText, "900", "1400", 1))
			}, "", strings.Replace(bothText, "900", "1400", 1)},
			{"the same line", func(t *testing.T, d api.Drive) {
				put(t, d, "jobs/order.txt", strings.Replace(nextText, "matte", "gloss", 1))
			}, "redo your change with rev", strings.Replace(nextText, "matte", "gloss", 1)},
			{"deleted", func(t *testing.T, d api.Drive) { commit(t, d, gone) }, "was deleted or moved", ""},
			{"changed and deleted", func(t *testing.T, d api.Drive) {
				put(t, d, "jobs/order.txt", nextText+"\npaper: cotton\n")
				commit(t, d, gone)
			}, "was deleted or moved", ""},
			{"deleted and replaced", func(t *testing.T, d api.Drive) {
				commit(t, d, gone)
				put(t, d, "jobs/order.txt", nextText)
			}, "was deleted or moved", nextText},
			{"folder deleted", func(t *testing.T, d api.Drive) {
				info, err := d.Info(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Deletes: api.GuardMeant, Ops: []api.Op{{Kind: api.OpDelete, Path: "jobs", Base: info.Seq}}}); err != nil {
					t.Fatal(err)
				}
			}, "was deleted or moved", ""},
			{"moved", func(t *testing.T, d api.Drive) { commit(t, d, moveOp("jobs/order.txt", "jobs/print.txt")) }, "moved to jobs/print.txt", ""},
			{"deleted and put back", func(t *testing.T, d api.Drive) {
				e := commit(t, d, gone)[0].Entry
				commit(t, d, api.Op{Kind: api.OpRestore, ID: e.ID, Base: e.Rev})
			}, "", bothText},
		} {
			t.Run(on.name+"/"+tc.name, func(t *testing.T) {
				d, w := on.open(t)
				file := put(t, d, "jobs/order.txt", readText)
				put(t, d, "keep.txt", "keep\n")
				last := put(t, d, "jobs/order.txt", nextText)
				a := connect(t, &racing{Drive: w, before: func() { tc.during(t, d) }})
				save := in{"path": "jobs/order.txt", "content": sentText, "rev": file.Rev, "file_id": file.ID}
				if tc.says == "" {
					a.ok("write", save, "both changes are in it now")
				} else {
					a.refused("write", save, tc.says)
				}
				if _, err := d.Stat(t.Context(), "jobs/order.txt"); tc.left == "" {
					want(t, api.CodeOf(err), api.CodeNotFound)
				} else {
					want(t, content(t, d, "jobs/order.txt"), tc.left)
				}
				if tc.name != "deleted" {
					return
				}
				// What the other writer had saved comes back with the file.
				page, err := d.History(t.Context(), api.HistoryOptions{ID: file.ID, Limit: 1})
				if err != nil {
					t.Fatal(err)
				}
				now := page.Changes[0].Entry
				want(t, now.Deleted, true)
				commit(t, d, api.Op{Kind: api.OpRestore, ID: file.ID, Base: now.Rev, RestoreRev: last.Rev})
				want(t, content(t, d, "jobs/order.txt"), nextText)
			})
		}
	}
}

// A person who has to allow the write sees only the write, and allowing it after
// a delete does not bring the file back.
func TestHeldWriteFromAnOlderRev(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		d, w := twoWriters[1].open(t)
		file := put(t, d, "order.txt", readText)
		put(t, d, "order.txt", nextText)
		rules, err := d.Rules(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.SetRules(t.Context(), api.Rules{Rev: rules.Rev, Rules: []api.Rule{{ID: "ask-first"}}}); err != nil {
			t.Fatal(err)
		}
		connect(t, w).refused("write", in{"path": "order.txt", "content": sentText, "rev": file.Rev, "file_id": file.ID})
		want(t, content(t, d, "order.txt"), nextText)
		holds, err := d.Holds(t.Context())
		if err != nil || len(holds) != 1 {
			t.Fatal(holds, err)
		}
		if deleted {
			commit(t, d, api.Op{Kind: api.OpDelete, Path: "order.txt"})
		}
		shown, err := d.Held(t.Context(), holds[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		want(t, len(shown.Commits[0].Ops), 1)
		want(t, shown.Commits[0].Ops[0].Kind, api.OpPut)
		want(t, shown.Commits[0].Stale, deleted)
		if !deleted {
			want(t, len(shown.Commits[0].Outcomes), 1)
			want(t, shown.Commits[0].Outcomes[0], api.Merged)
		}
		done, err := d.SettleHold(t.Context(), holds[0].ID, true, shown.Mark)
		if err != nil {
			t.Fatal(err)
		}
		want(t, done.Stale == 1, deleted)
		want(t, done.Applied == 1, !deleted)
		if deleted {
			_, err := d.Stat(t.Context(), "order.txt")
			want(t, api.CodeOf(err), api.CodeNotFound)
		} else {
			want(t, content(t, d, "order.txt"), bothText)
		}
	}
}

// An agent that asks for the same write again, after someone changed another
// line, still waits for one decision.
func TestSameHeldWriteAgainIsOneHold(t *testing.T) {
	for _, between := range []string{"nothing", "another line", "current at first request"} {
		t.Run(between, func(t *testing.T) {
			d, w := twoWriters[1].open(t)
			file := put(t, d, "order.txt", readText)
			if between != "current at first request" {
				put(t, d, "order.txt", nextText)
			}
			rules, err := d.Rules(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.SetRules(t.Context(), api.Rules{Rev: rules.Rev, Rules: []api.Rule{{ID: "ask-first"}}}); err != nil {
				t.Fatal(err)
			}
			a := connect(t, w)
			save := in{"path": "order.txt", "content": sentText, "rev": file.Rev, "file_id": file.ID}
			a.refused("write", save)
			if between != "nothing" {
				put(t, d, "order.txt", strings.Replace(nextText, "900", "1400", 1))
			}
			a.refused("write", save)
			holds, err := d.Holds(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(holds) != 1 {
				t.Fatalf("the person is asked %d times about one write", len(holds))
			}
			shown, err := d.Held(t.Context(), holds[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.SettleHold(t.Context(), holds[0].ID, true, shown.Mark); err != nil {
				t.Fatal(err)
			}
			wantText := bothText
			if between != "nothing" {
				wantText = strings.Replace(bothText, "900", "1400", 1)
			}
			want(t, content(t, d, "order.txt"), wantText)
		})
	}
}
