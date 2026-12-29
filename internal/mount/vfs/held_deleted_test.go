package vfs

import (
	"context"
	"errors"
	"maps"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/client"
	srv "github.com/bonito-labs/drive/internal/server"
)

// heldPut sees one edit that a mount sends, and can keep or lose its answer.
type heldPut struct {
	api.Drive
	mode string // "", "late" or "lost"
	text string // the content of that edit

	mu      sync.Mutex
	first   *api.CommitRequest
	release chan struct{}
	down    bool
}

func (d *heldPut) Commit(ctx context.Context, q api.CommitRequest) (api.CommitResult, error) {
	d.mu.Lock()
	down := d.down
	d.mu.Unlock()
	if down {
		return api.CommitResult{}, errDown
	}
	res, err := d.Drive.Commit(ctx, q)
	d.mu.Lock()
	first := d.first == nil && len(q.Ops) == 1 && q.Ops[0].Kind == api.OpPut && string(q.Ops[0].Content.Inline) == d.text
	if first {
		d.first = &q
		d.down = d.mode == "lost"
	}
	d.mu.Unlock()
	switch {
	case first && d.mode == "late":
		select {
		case <-ctx.Done():
			return api.CommitResult{}, ctx.Err()
		case <-d.release:
		}
	case first && d.mode == "lost":
		return api.CommitResult{}, errDown
	}
	return res, err
}

func (d *heldPut) sent() *api.CommitRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.first
}

func (d *heldPut) offline(down bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.down = down
}

// Only edits wait for a person. The writer who asked for one deletes the file
// before or after the answer.
func TestDeleteFileWithHeldEdit(t *testing.T) {
	const path = "notes.txt"
	for _, tc := range []struct {
		name    string
		mode    string // of heldPut
		keep    bool   // no delete at all
		before  bool   // the person answers while the writer is offline with the delete
		reopen  bool   // after the delete was sent
		offline bool   // the delete itself is only sent after a restart
		other   string // the same edit, or another one, by a second session of the token
		later   bool   // the answer is for a later save, and the first one waits
		again   bool   // saved anew right after the delete, then deleted for good
		many    bool   // so many deletes that they wait as well
		gone    bool   // the owner deleted the file while the edit waits
		approve bool
		holds   int    // that wait after the delete, before the late answer
		want    string // on the drive in the end, "" when it is deleted
	}{
		{name: "control, approved", keep: true, approve: true, holds: 1, want: "B"},
		{name: "control, refused", keep: true, holds: 1, want: "seed"},
		{name: "approve last", approve: true},
		{name: "refuse last"},
		{name: "reopened, approve last", reopen: true, approve: true},
		{name: "deleted offline, approve last", offline: true, approve: true},
		{name: "late answer, approve last", mode: "late", approve: true},
		{name: "lost answer, approve last", mode: "lost", approve: true},
		{name: "later save, late answer, approve last", mode: "late", later: true, approve: true},
		{name: "later save, lost answer, approve last", mode: "lost", later: true, approve: true},
		{name: "saved again, approve last", again: true, approve: true},
		{name: "gone already, approve last", gone: true, approve: true},
		{name: "gone already, late answer, approve last", mode: "late", gone: true, approve: true},
		{name: "approve first", before: true, approve: true},
		{name: "refuse first", before: true},
		{name: "shared, approve last", other: "B", approve: true, holds: 1, want: "B"},
		{name: "shared, reopened, approve last", other: "B", reopen: true, approve: true, holds: 1, want: "B"},
		{name: "shared, refuse last", other: "B", holds: 1},
		{name: "other edit, approve last", other: "A", approve: true, holds: 1, want: "A"},
		{name: "delete waits too, approve last", many: true, approve: true, holds: 2, want: "B"},
		{name: "delete waits too, refuse last", many: true, holds: 2, want: "seed"},
	} {
		for _, backend := range []string{"HTTP", "memory"} {
			t.Run(tc.name+"/"+backend, func(t *testing.T) {
				must := func(err error) {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
				}
				owner, agent, second := heldEditDrive(t, backend)
				ops := []api.Op{{Kind: api.OpPut, Path: path, Content: &api.Content{Size: 4, Inline: []byte("seed")}}}
				want := map[string]string{}
				if tc.want != "" {
					want[path] = tc.want
				}
				if tc.many {
					for _, name := range []string{"a", "b", "c", "d", "e", "f", "g"} {
						ops = append(ops, api.Op{Kind: api.OpPut, Path: name, Content: &api.Content{Size: 1, Inline: []byte(name)}})
						want[name] = name
					}
				}
				made, err := owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
				must(err)
				seed := made.Results[0].Entry
				_, err = owner.SetRules(bg, api.Rules{Rules: []api.Rule{{ID: "own", What: []api.Act{api.ActEdit}, Effect: api.RuleHold}}})
				must(err)

				text := "B"
				if tc.later {
					text = "C"
				}
				d := &heldPut{Drive: agent, mode: tc.mode, text: text, release: make(chan struct{})}
				r := &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: d}}
				reopen := func() {
					t.Helper()
					if r.fs != nil {
						must(r.fs.Close())
					}
					r.open()
				}
				reopen()
				t.Cleanup(func() { r.fs.Close() })
				holds := func() []api.Hold {
					t.Helper()
					list, err := owner.Holds(bg)
					must(err)
					return list
				}
				// What the mount does by itself with what it hears.
				settle := func() {
					t.Helper()
					r.waitFor("the drive", r.fs.current.Load)
					must(r.fs.catchUp(bg))
					r.fs.checkHeld(bg)
					ctx, cancel := context.WithTimeout(bg, 5*time.Second)
					defer cancel()
					r.fs.Flush(ctx)
					must(ctx.Err())
					must(r.fs.catchUp(bg))
				}
				show := func(when string) (map[string]string, api.Entry) {
					t.Helper()
					page, err := owner.List(bg, api.ListOptions{Recursive: true})
					must(err)
					files, at := map[string]string{}, api.Entry{}
					for _, e := range page.Entries {
						_, data, err := api.ReadFile(bg, owner, e.ID, e.Rev, 1024)
						must(err)
						if files[e.Path] = string(data); e.Path == path {
							at = e
						}
					}
					st := r.fs.Status()
					t.Logf("%s: drive %q same id %t rev %d, here %q, %d unsent, %d holds", when, files[path], at.ID == seed.ID, at.Rev, r.tree()[path], st.Unsent, len(holds()))
					return files, at
				}

				must(r.save(path, "B"))
				r.waitFor("request for a person", func() bool { return len(holds()) == 1 && (tc.mode != "" && !tc.later || r.held(path) != "") })
				edit := holds()[0].ID
				var theirs *api.CommitRequest
				if tc.later {
					must(r.save(path, text))
				}
				r.waitFor("the edit to be sent", func() bool { return d.sent() != nil })
				if tc.other != "" {
					q := *d.sent()
					q.Key, q.Session = api.NewKey(), "second"
					if tc.other != "B" {
						op := q.Ops[0]
						op.Content = &api.Content{Size: 1, Inline: []byte(tc.other)}
						q.Ops = []api.Op{op}
					}
					theirs = &q
					_, err := second.Commit(bg, q)
					var held *api.Error
					if !errors.As(err, &held) || held.Code != api.CodeHeld || (held.Hold == edit) != (tc.other == "B") {
						t.Fatalf("second session: %v", err)
					}
					if tc.other != "B" {
						edit = held.Hold
					}
				}
				discard := func() {
					t.Helper()
					_, err := owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpDelete, ID: seed.ID, Base: seed.Rev}}})
					must(err)
				}
				d.offline(tc.offline || tc.before || tc.mode == "lost")
				switch {
				case tc.keep:
				case tc.gone && tc.mode == "":
					func() {
						r.fs.order.Lock() // the mount hears of it and has not sent anything since
						defer r.fs.order.Unlock()
						discard()
						page, err := agent.Changes(bg, seed.Rev, 0)
						must(err)
						must(r.fs.apply(bg, page))
						must(r.remove(path))
					}()
				default:
					if tc.gone {
						discard()
					}
					must(r.remove(path))
				}
				if tc.again {
					must(r.save(path, "C"))
					r.waitFor("request for the later save", func() bool { return r.held(path) != "" && r.held(path) != edit })
					edit = r.held(path)
					must(r.remove(path))
				}
				if tc.many {
					for name := range want {
						if name != path {
							must(r.remove(name))
						}
					}
				}
				if tc.before {
					_, err := apitest.Settle(bg, owner, edit, tc.approve)
					must(err)
				}
				if tc.mode == "late" {
					close(d.release)
				}
				if tc.offline || tc.before || tc.mode == "lost" {
					must(r.fs.Close())
					r.fs = nil
					d.offline(false)
					reopen()
				}
				settle()
				if tc.reopen {
					reopen()
					settle()
				}
				files, _ := show("after the delete")
				if _, there := files[path]; there != (tc.keep || tc.many) {
					t.Errorf("after the delete the drive has %q", files)
				}
				if got := holds(); len(got) != tc.holds {
					t.Errorf("%d approvals after the delete, want %d: %+v", len(got), tc.holds, got)
				}

				if tc.many {
					for _, h := range holds() {
						if h.Reason == api.HeldDeletes {
							_, err := apitest.Settle(bg, owner, h.ID, false)
							must(err)
						}
					}
				}
				if !tc.before {
					// An approval that is gone cannot do anything any more.
					if _, err := apitest.Settle(bg, owner, edit, tc.approve); err != nil && (api.CodeOf(err) != api.CodeNotFound || tc.holds != 0) {
						t.Fatal(err)
					}
				}
				if theirs != nil {
					// The other session gets the answer to what it asked.
					res, err := second.Commit(bg, *theirs)
					if tc.approve && (err != nil || len(res.Results) != 1 || res.Results[0].Entry.ID != seed.ID) || !tc.approve && api.CodeOf(err) != api.CodeForbidden {
						t.Errorf("second session got %+v, %v", res, err)
					}
				}
				for _, when := range []string{"after the answer", "after a restart"} {
					settle()
					if tc.many {
						r.waitFor("the files that stay", func() bool { return maps.Equal(r.tree(), want) || tc.keep })
					}
					files, at := show(when)
					if !maps.Equal(files, want) {
						t.Errorf("%s the drive has %q, want %q", when, files, want)
					}
					if tc.want != "" && at.ID != seed.ID {
						t.Errorf("%s the file is another one: %+v", when, at)
					}
					here := want
					if tc.keep && !tc.approve {
						here = map[string]string{path: "B"} // refused, and only on this computer
					}
					if got := r.tree(); !maps.Equal(got, here) {
						t.Errorf("%s the mount has %q, want %q", when, got, here)
					}
					if got := holds(); len(got) != 0 {
						t.Errorf("%s: %d approvals left", when, len(got))
					}
					reopen()
				}
			})
		}
	}
}

// heldEditDrive is a drive with its owner and two sessions of one agent.
func heldEditDrive(t *testing.T, backend string) (owner, agent, second api.Drive) {
	t.Helper()
	who := actor("ada")
	who.Kind = api.AgentToken
	if backend == "memory" {
		m := apitest.NewMem("team")
		return m.Open(apitest.Grant{Actor: actor("olga"), Owner: true}), m.Open(apitest.Grant{Actor: who}), m.Open(apitest.Grant{Actor: who})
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
	owner, err = account.Open(bg, team.ID)
	must(err)
	_, err = s.Store.AddUser(bg, api.User{ID: who.User, Name: who.Name})
	must(err)
	must(account.SetMember(bg, team.ID, who.User, api.Editor))
	token, err := s.Store.Issue(bg, who.User, api.TokenRequest{Label: who.Label, Kind: who.Kind})
	must(err)
	open := func(session string) api.Drive {
		d, err := client.New(client.Config{URL: web.URL, Token: token.Secret, Session: session}).Open(bg, team.ID)
		must(err)
		return d
	}
	return owner, open("first"), open("second")
}
