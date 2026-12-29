package store

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestHeldDeletedFolders(t *testing.T) {
	for _, backend := range []string{"store", "memory"} {
		for _, what := range []string{"empty", "partial", "moved", "stale"} {
			t.Run(backend+"/"+what, func(t *testing.T) {
				var owner, bot api.Drive
				if backend == "store" {
					s, a, d := owned(t, t.TempDir(), nil)
					defer s.Close()
					owner = d
					_, bot = agent(t, a, d, "", 0)
				} else {
					m := apitest.NewMem("team")
					owner = m.Open(apitest.Grant{Actor: api.Actor{User: "a", Kind: api.DeviceToken}, Owner: true})
					bot = m.Open(apitest.Grant{Actor: api.Actor{User: "a", Kind: api.AgentToken}})
				}
				checkDeletedFolders(t, owner, bot, what)
			})
		}
	}
}

func checkDeletedFolders(t *testing.T, owner, bot api.Drive, what string) {
	mkdir := func(path string) api.Entry {
		return apply(t, owner, api.Op{Kind: api.OpMkdir, Path: path})
	}
	side := mkdir("side")
	ops := []api.Op{{Kind: api.OpDelete, ID: side.ID, Base: side.Rev}}
	if what == "empty" {
		setRules(t, owner, api.Rule{ID: "ask-first"})
	} else {
		many(t, owner, "in/files", 6)
		mkdir("in/drop")
		last := mkdir("in/old")
		parent := entry(t, owner, "in")
		if what == "moved" {
			ops = append(ops, api.Op{Kind: api.OpMove, ID: parent.ID, Base: parent.Rev, To: "moved"})
		}
		ops = append(ops, api.Op{Kind: api.OpDelete, ID: parent.ID, Base: last.Rev})
		if what == "stale" {
			ops = append(ops, put("out", text("asked")))
		}
	}
	_, id := putAside(t, bot, ops...)
	putAside(t, bot, ops...) // a second key must not double the list
	check := func(reader api.Drive, want ...string) api.HeldDetail {
		t.Helper()
		d, err := reader.Held(bg, id)
		if err != nil || len(d.Commits) != 1 {
			t.Fatal(d, err)
		}
		data, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		var preview struct {
			DeletedFolders []string `json:"deleted_folders"`
			Truncated      bool     `json:"deleted_folders_truncated"`
		}
		if err := json.Unmarshal(data, &preview); err != nil || preview.Truncated || !slices.Equal(preview.DeletedFolders, want) {
			t.Errorf("deleted folders %+v, want %v, err %v", preview, want, err)
		}
		return d
	}
	check(bot)
	var shown api.HeldDetail
	switch what {
	case "empty":
		shown = check(owner, "side")
	case "partial":
		check(owner, "in", "side")
		mkdir("in/new")
		first := check(owner, "in/drop", "in/files", "in/old", "side")
		mkdir("in/old/new")
		shown = check(owner, "in/drop", "in/files", "side")
		if !slices.Equal(first.Goes, shown.Goes) || !slices.Equal(shown.Commits[0].Outcomes, []api.Outcome{api.Applied, api.Unchanged}) {
			t.Fatal(first, shown)
		}
		if _, err := owner.SettleHold(bg, id, true, first.Mark); api.CodeOf(err) != api.CodeStale {
			t.Fatal("old mark:", err)
		}
	case "moved":
		check(owner, "moved", "side")
		mkdir("in/new")
		shown = check(owner, "moved/drop", "moved/files", "moved/old", "side")
	case "stale":
		save(t, owner, "out", 0, text("mine"))
		shown = check(owner) // even the earlier delete of side is rolled back
		if !shown.Commits[0].Stale {
			t.Fatal(shown)
		}
	}
	if got, err := owner.SettleHold(bg, id, true, shown.Mark); err != nil || shown.Would == nil || got != *shown.Would {
		t.Fatal(got, shown.Would, err)
	}
	if what == "stale" {
		entry(t, owner, "side")
	} else if _, err := owner.Stat(bg, "side"); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal("side should be gone:", err)
	}
}
