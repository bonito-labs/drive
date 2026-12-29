package store

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestRecoverSharedCreate(t *testing.T) {
	for _, which := range []string{"repeat", "two approvals", "later create", "same key", "refused"} {
		t.Run(which, func(t *testing.T) {
			s, a, owner := owned(t, t.TempDir(), time.Now)
			defer s.Close()
			setRules(t, owner, api.Rule{ID: "own", What: []api.Act{api.ActCreate}, Effect: api.RuleHold})
			_, bot := agent(t, a, owner, "", 0)
			hold := func(req api.CommitRequest) string {
				t.Helper()
				_, err := bot.Commit(bg, req)
				var e *api.Error
				if !errors.As(err, &e) || e.Code != api.CodeHeld || e.Hold == "" {
					t.Fatalf("expected a hold for %s, got %v", req.Key, err)
				}
				return e.Hold
			}
			decide := func(id string, approve bool) {
				t.Helper()
				d, err := owner.Held(bg, id)
				if err != nil {
					t.Fatal(err)
				}
				r, err := owner.SettleHold(bg, id, approve, d.Mark)
				if err != nil || approve && r.Applied != 1 {
					t.Fatal(r, err)
				}
			}
			first := api.CommitRequest{Key: "a", Session: "a", Ops: []api.Op{put("x", text("same"))}}
			second := api.CommitRequest{Key: "b", Session: "b", Ops: []api.Op{put("x", text("same"))}}
			h := hold(first)
			if hold(first) != h {
				t.Fatal("retry changed hold")
			}
			var other string
			switch which {
			case "repeat":
				if hold(second) != h {
					t.Fatal("different holds")
				}
			case "two approvals", "refused":
				now := time.Now().UTC()
				second.Ops[0].ModTime = &now
				other = hold(second)
				if h == other {
					t.Fatal("grouped different requests")
				}
			}
			decide(h, true)
			// Recovery can read the first answer before the second approval.
			hash, err := first.RequestHash()
			if err != nil {
				t.Fatal(err)
			}
			got, err := bot.Commit(bg, api.CommitRequest{Key: first.Key, AnswerFor: hash[:]})
			if err != nil || got.Results[0].Outcome != api.Applied {
				t.Fatal(got, err)
			}
			e := got.Results[0].Entry
			if other != "" {
				decide(other, which != "refused")
			}
			del := api.CommitRequest{Key: "remove", Session: "a", Deletes: api.GuardHold, Ops: []api.Op{{Kind: api.OpDelete, ID: e.ID, Path: e.Path, Base: e.Rev}}}
			if which == "same key" || which == "refused" {
				if _, err := bot.Commit(bg, del); err != nil {
					t.Fatal(err)
				}
				if _, err := owner.Stat(bg, "x"); api.CodeOf(err) != api.CodeNotFound {
					t.Fatal("sole create still present", err)
				}
				return
			}
			b, err := bot.Commit(bg, second)
			if err != nil || b.Results[0].Entry != e || (which == "repeat" && !reflect.DeepEqual(got, b)) ||
				(which != "repeat" && b.Results[0].Outcome != api.Unchanged) {
				t.Fatal(b, err)
			}
			id := hold(del)
			if hold(del) != id {
				t.Fatal("retry changed delete hold")
			}
			decide(id, false)
			if live, err := owner.Stat(bg, "x"); err != nil || live != e {
				t.Fatal(live, err)
			}
			if again, err := bot.Commit(bg, first); err != nil || !reflect.DeepEqual(again, got) {
				t.Fatal(again, err)
			}
			del.Key, del.Ops[0].Path = "ordinary", ""
			if _, err := bot.Commit(bg, del); err != nil {
				t.Fatal("ordinary delete", err)
			}
		})
	}
}

func TestRecoverSharedCreateAfterFolderMove(t *testing.T) {
	for _, which := range []string{"back", "replaced", "alone"} {
		t.Run(which, func(t *testing.T) {
			s, _, d := owned(t, t.TempDir(), time.Now)
			defer s.Close()
			newFile := put("a/spec.md", text("same"))
			file := apply(t, d, newFile)
			if which != "alone" {
				apply(t, d, newFile)
			}
			move(t, d, "a", "away")
			want := file
			if which == "replaced" {
				want = apply(t, d, newFile)
				if want.ID == file.ID {
					t.Fatal("expected a replacement")
				}
			} else {
				move(t, d, "away", "a")
			}
			_, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Deletes: api.GuardHold,
				Ops: []api.Op{{Kind: api.OpDelete, ID: file.ID, Path: file.Path, Base: file.Rev}}})
			if which == "alone" {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := d.Stat(bg, file.Path); api.CodeOf(err) != api.CodeNotFound {
					t.Fatalf("sole create remains: %v", err)
				}
				return
			}
			if which == "back" && api.CodeOf(err) != api.CodeHeld || which == "replaced" && api.CodeOf(err) != api.CodeStale {
				t.Fatalf("unexpected recovery result: %v", err)
			}
			if got, err := d.Stat(bg, file.Path); err != nil || got != want {
				t.Fatal(got, err)
			}
			if which == "replaced" {
				if got, err := d.Stat(bg, "away/spec.md"); err != nil || got.ID != file.ID || got.Rev != file.Rev {
					t.Fatal(got, err)
				}
			}
		})
	}
}
