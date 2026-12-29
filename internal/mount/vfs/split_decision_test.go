package vfs

import (
	"context"
	"maps"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	srv "github.com/bonito-labs/drive/internal/server"
)

// Two sessions ask to edit one file and a person answers each differently. The
// news of the approved edit must not ask again for the refused one.
func TestRefusedEditStaysRefused(t *testing.T) {
	const path = "notes.txt"
	for _, tc := range []struct {
		name          string
		online        bool // the writer hears both answers without a restart
		refusedFirst  bool // and hears the refusal before the other edit arrives
		seed, a, b    string
		approveB      bool // approved as well, which merges or copies it
		merged        string
		pending       bool // the writer hears of A while B still waits
		laterReplaces bool
		lookup        *api.Error // what the first lookups of the answer get
		unsure        bool       // and whether that leaves the answer open
	}{
		{name: "restart", seed: "seed", a: "A", b: "B"},
		{name: "online", online: true, seed: "seed", a: "A", b: "B"},
		{name: "refused-first", online: true, refusedFirst: true, seed: "seed", a: "A", b: "B"},
		{name: "pending", pending: true, seed: "seed", a: "A", b: "B"},
		{name: "pending-later-save", pending: true, laterReplaces: true, seed: "seed", a: "A", b: "B"},
		{name: "lookup-down", seed: "seed", a: "A", b: "B", lookup: api.Errorf(api.CodeUnavailable, "down"), unsure: true},
		{name: "lookup-old-server", seed: "seed", a: "A", b: "B", lookup: api.Errorf(api.CodeInvalid, "no operations")},
		{name: "merged", seed: "1\n2\n3\n4\n5\n", a: "one\n2\n3\n4\n5\n", b: "1\n2\n3\n4\nfive\n", approveB: true, merged: "one\n2\n3\n4\nfive\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			made, err := owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: path, Content: &api.Content{Size: int64(len(tc.seed)), Inline: []byte(tc.seed)}}}})
			must(err)
			seed := made.Results[0].Entry
			_, err = owner.SetRules(bg, api.Rules{Rules: []api.Rule{{ID: "own", What: []api.Act{api.ActCreate, api.ActEdit}, Effect: api.RuleHold}}})
			must(err)
			open := func(r *rig) {
				r.fs, err = Open(bg, Options{Drive: r.drive, Dir: r.dir, Session: r.name, Own: func(a api.Actor) bool { return a.User == ada.User && a.Label == ada.Label }})
				must(err)
				r.waitFor("the drive", r.fs.current.Load)
			}
			shut := func(r *rig) {
				if r.fs != nil {
					must(r.fs.Close())
					r.fs = nil
				}
			}
			connect := func(session string) *rig {
				d, err := client.New(client.Config{URL: web.URL, Token: token.Secret, Session: session}).Open(bg, team.ID)
				must(err)
				r := &rig{t: t, name: session, dir: t.TempDir(), drive: &flaky{Drive: &lookups{Drive: d}}}
				open(r)
				t.Cleanup(func() { shut(r) })
				return r
			}
			waiting := func() (ids []string) {
				t.Helper()
				list, err := owner.Holds(bg)
				must(err)
				for _, h := range list {
					ids = append(ids, h.ID)
				}
				return ids
			}
			ask := func(r *rig, text string) string {
				t.Helper()
				before := waiting()
				must(r.save(path, text))
				var id string
				r.waitFor("request for a person", func() bool {
					for _, h := range waiting() {
						if !slices.Contains(before, h) {
							id = h
						}
					}
					return id != "" && r.held(path) == id
				})
				r.fs.order.Lock() // the sender takes back what it asked before
				r.fs.order.Unlock()
				return id
			}
			decide := func(id string, approve bool) {
				t.Helper()
				h, err := owner.Held(bg, id)
				must(err)
				_, err = owner.SettleHold(bg, id, approve, h.Mark)
				must(err)
			}
			// Everything the mount does by itself with what it hears.
			settle := func(r *rig) {
				t.Helper()
				must(r.fs.catchUp(bg))
				r.fs.checkHeld(bg)
				ctx, cancel := context.WithTimeout(bg, 5*time.Second)
				defer cancel()
				r.fs.Flush(ctx)
				must(ctx.Err())
				must(r.fs.catchUp(bg))
			}
			drive := func() map[string]string {
				t.Helper()
				page, err := owner.List(bg, api.ListOptions{Recursive: true})
				must(err)
				out := map[string]string{}
				for _, e := range page.Entries {
					_, data, err := api.ReadFile(bg, owner, e.ID, e.Rev, 1024)
					must(err)
					out[e.Path] = string(data)
					if e.Path == path && e.ID != seed.ID {
						t.Fatal("the file was replaced")
					}
				}
				return out
			}
			refused := func(when string, r *rig, text string) {
				t.Helper()
				st := r.fs.Status()
				if got, _ := r.read(path); got != text {
					t.Errorf("%s: %q here, want %q", when, got, text)
				}
				if st.Unsent != 1 || len(st.Problems) != 1 || st.Problems[0].Message != saidNoWords {
					t.Errorf("%s: %d unsent, %+v", when, st.Unsent, st.Problems)
				}
				if ids := waiting(); len(ids) != 0 {
					t.Fatalf("%s: asked again without a new save: %v", when, ids)
				}
				if got, want := drive(), map[string]string{path: tc.a}; !maps.Equal(got, want) {
					t.Fatalf("%s: drive has %q", when, got)
				}
			}

			writer, peer := connect("writer"), connect("peer")
			first, second := ask(peer, tc.a), ask(writer, tc.b)
			shut(peer)
			if !tc.online {
				shut(writer)
			}
			if tc.refusedFirst {
				decide(second, false)
				writer.fs.checkHeld(bg)
				if got := writer.held(path); got != saidNo {
					t.Fatalf("refused edit is held as %q", got)
				}
				decide(first, true)
			} else {
				decide(first, true)
				if tc.pending {
					open(writer)
					settle(writer)
					if ids := waiting(); !slices.Equal(ids, []string{second}) || writer.held(path) != second {
						t.Fatalf("pending request changed: %v, here %s", ids, writer.held(path))
					}
				}
				if tc.laterReplaces {
					third := ask(writer, "C")
					if ids := waiting(); !slices.Equal(ids, []string{third}) {
						t.Fatalf("a later save left %v, want only %s", ids, third)
					}
					return
				}
				decide(second, tc.approveB)
			}
			answers := writer.drive.Drive.(*lookups)
			answers.fail.Store(tc.lookup)
			if writer.fs == nil {
				open(writer)
			}
			settle(writer)
			if tc.unsure {
				if ids := waiting(); len(ids) != 0 || writer.held(path) != second {
					t.Fatalf("without an answer: %v wait, here %s", ids, writer.held(path))
				}
				answers.fail.Store(nil)
				settle(writer)
			}
			if tc.approveB {
				if st := writer.fs.Status(); len(st.Problems) != 0 && st.Problems[0].Message == saidNoWords {
					t.Fatalf("an approved edit is shown as refused: %+v", st)
				}
				if got, want := drive(), map[string]string{path: tc.merged}; !maps.Equal(got, want) {
					t.Fatalf("drive has %q", got)
				}
				return
			}
			refused("after the answers", writer, tc.b)
			for range 2 {
				shut(writer)
				open(writer)
				settle(writer)
				refused("after a restart", writer, tc.b)
			}

			// A real edit asks, once, and only for itself.
			third := ask(writer, "C")
			h, err := owner.Held(bg, third)
			must(err)
			if len(h.Commits) != 1 || len(h.Commits[0].Ops) != 1 || h.Commits[0].Ops[0].ID != seed.ID || string(h.Commits[0].Ops[0].Content.Inline) != "C" {
				t.Fatalf("later edit asks for %+v", h.Commits)
			}
			if got, want := drive(), map[string]string{path: tc.a}; !maps.Equal(got, want) {
				t.Fatalf("drive has %q before the later edit is approved", got)
			}
			// So does saving the refused bytes again.
			decide(third, false)
			writer.fs.checkHeld(bg)
			ask(writer, tc.b)
		})
	}
}

// lookups can fail to say what became of an earlier request.
type lookups struct {
	api.Drive
	fail atomic.Pointer[api.Error]
}

func (d *lookups) Commit(ctx context.Context, q api.CommitRequest) (api.CommitResult, error) {
	if err := d.fail.Load(); err != nil && q.AnswerFor != nil {
		return api.CommitResult{}, err
	}
	return d.Drive.Commit(ctx, q)
}

// held is what the file waits for here.
func (r *rig) held(path string) string {
	ino, err := r.walk(path)
	if err != nil {
		return ""
	}
	r.fs.mu.Lock()
	defer r.fs.mu.Unlock()
	return r.fs.nodes[ino].Hold
}
