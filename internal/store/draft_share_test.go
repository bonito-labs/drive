package store

import (
	"fmt"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestAgentsLeaveDraftsToPeople(t *testing.T) {
	defer func(all, one, people int) { maxDrafts, maxAgentDrafts, peopleDrafts = all, one, people }(maxDrafts, maxAgentDrafts, peopleDrafts)
	maxDrafts, maxAgentDrafts, peopleDrafts = 20, 5, 8
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	info, _ := d.Info(bg)
	many(t, d, "team", 1)
	made := 0
	make := func(by *Account) error {
		made++
		_, err := by.CreateDraft(bg, info.ID, api.DraftRequest{Name: fmt.Sprint("draft ", made)})
		return err
	}
	for n := range 4 {
		bot, open := agent(t, a, d, "team", 0)
		child, _ := agent(t, bot, open, "team", 0)
		count := 0
		for count < 20 && make([]*Account{bot, child}[count%2]) == nil {
			count++
		}
		if want := [4]int{5, 5, 2}[n]; count != want {
			t.Fatalf("agent %d made %d, want %d", n, count, want)
		}
	}
	if err := make(a); err != nil {
		t.Fatal("no room for a person:", err)
	}
}

func TestADraftNameTellsNothing(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	info, _ := d.Info(bg)
	many(t, d, "team", 1)
	many(t, d, "private", 1)
	hidden, err := a.CreateDraft(bg, info.ID, api.DraftRequest{Name: "salaries", Folder: "private"})
	if err != nil {
		t.Fatal(err)
	}
	bot, _ := agent(t, a, d, "team", 0)
	own, err := bot.CreateDraft(bg, info.ID, api.DraftRequest{Name: "Salaries"})
	if err != nil || own.Name != "Salaries" {
		t.Fatal(own.Name, err)
	}
	if _, err := bot.CreateDraft(bg, info.ID, api.DraftRequest{Name: "salaries"}); api.CodeOf(err) != api.CodeExists {
		t.Fatal("its own name is taken:", err)
	}
	opens := func(by *Account, name, id string) {
		t.Helper()
		open, err := by.Open(bg, info.ID+"/"+name)
		if err != nil {
			t.Fatal(name, err)
		}
		if got := open.(*Drive).id; got != id {
			t.Fatal(name, "opens", got, "want", id)
		}
	}
	opens(bot, "salaries", own.ID)
	opens(a, "salaries", hidden.ID)
	all, err := a.Drafts(bg, info.ID)
	if err != nil || len(all) != 2 || all[0].Name == all[1].Name && all[0].ID != all[1].ID {
		t.Fatal(all, err)
	}
	for _, draft := range all {
		opens(a, draft.Name, draft.ID)
	}
	if _, err := a.CreateDraft(bg, info.ID, api.DraftRequest{Name: labelled("Salaries", own.ID)}); api.CodeOf(err) != api.CodeExists {
		t.Fatal(err)
	}
}
