package store

import (
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// A folder with a new empty child can have exactly the same file counts as
// one that will be deleted. The preview must tell the two apart.
func TestHeldPreviewShowsWhatEachChangeDoes(t *testing.T) {
	for _, backend := range []string{"store", "memory"} {
		t.Run(backend, func(t *testing.T) {
			for _, what := range []string{"clean", "new folder", "changed file", "refused"} {
				t.Run(what, func(t *testing.T) {
					var owner, bot api.Drive
					if backend == "store" {
						s, a, d := owned(t, t.TempDir(), nil)
						defer s.Close()
						owner = d
						_, bot = agent(t, a, d, "", 0)
					} else {
						m := apitest.NewMem("team")
						owner = m.Open(apitest.Grant{Actor: api.Actor{User: "a", Name: "Ann", Kind: api.DeviceToken}, Owner: true})
						bot = m.Open(apitest.Grant{Actor: api.Actor{User: "a", Name: "Ann", Kind: api.AgentToken}})
					}
					checkHeldPreview(t, owner, bot, what)
				})
			}
		})
	}
}

func checkHeldPreview(t *testing.T, owner, bot api.Drive, what string) {
	t.Helper()
	save(t, owner, "in/one", 0, text("1"))
	last := save(t, owner, "in/two", 0, text("2"))
	setRules(t, owner, api.Rule{ID: "ask-first"})
	ops := []api.Op{expecting(entry(t, owner, "in")), put("out", text("new")), {Kind: api.OpDelete, Path: "in", Base: last.Rev}}
	for range 2 {
		if err := commitOps(bot, ops...); api.CodeOf(err) != api.CodeHeld {
			t.Fatal(err)
		}
	}
	holds, err := owner.Holds(bg)
	if err != nil || len(holds) != 1 {
		t.Fatal(holds, err)
	}
	id := holds[0].ID
	first, err := owner.Held(bg, id)
	if err != nil {
		t.Fatal(err)
	}
	want := []api.Outcome{api.Applied, api.Applied}
	files := 2
	switch what {
	case "new folder":
		if err := commitOps(owner, api.Op{Kind: api.OpMkdir, Path: "in/empty"}); err != nil {
			t.Fatal(err)
		}
		want[1] = api.Unchanged
	case "changed file":
		save(t, owner, "in/two", last.Rev, text("edited"))
		want[1], files = api.Unchanged, 1
	case "refused":
		save(t, owner, "out", 0, text("mine"))
		want, files = nil, 0
	}
	for _, reader := range []api.Drive{bot, owner} {
		shown, err := reader.Held(bg, id)
		if err != nil || len(shown.Commits) != 1 || len(shown.Commits[0].Ops) != 2 {
			t.Fatalf("asked: %+v %v", shown, err)
		}
		// Only the person deciding sees outcomes. The hidden folder
		// check and repeated request must not get a place in them.
		fields := shown.Commits[0]
		if reader == bot {
			if shown.Would != nil || len(fields.Outcomes) != 0 || fields.Stale {
				t.Fatalf("agent saw a preview: %+v", shown)
			}
			continue
		}
		if fields.Stale != (what == "refused") || !slices.Equal(fields.Outcomes, want) {
			t.Fatalf("outcomes %v, stale %v, want %v for %s", fields.Outcomes, fields.Stale, want, what)
		}
		if shown.Would == nil || shown.Would.Files != files {
			t.Fatal(shown.Would)
		}
		if what != "clean" {
			if _, err := owner.SettleHold(bg, id, true, first.Mark); api.CodeOf(err) != api.CodeStale {
				t.Fatalf("earlier preview: %v", err)
			}
		}
		got, err := owner.SettleHold(bg, id, true, shown.Mark)
		if err != nil || got != *shown.Would {
			t.Fatal(got, shown.Would, err)
		}
	}
	if _, err := owner.Stat(bg, "in"); (what == "clean" && api.CodeOf(err) != api.CodeNotFound) || (what != "clean" && err != nil) {
		t.Fatal("folder after approval:", err)
	}
	if what == "new folder" {
		entry(t, owner, "in/empty")
	}
}
