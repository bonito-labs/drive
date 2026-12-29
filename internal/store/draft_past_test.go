package store

import (
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// Access to only a draft gives no content that was gone when the draft was made.
// The log stays whole, as undo, diff and export need it.
func TestDraftTokenSeesNothingFromBeforeTheDraft(t *testing.T) {
	for _, folder := range []string{"", "docs"} {
		t.Run("draft of "+folder, func(t *testing.T) {
			s, a, d := owned(t, t.TempDir(), time.Now)
			defer s.Close()
			old := save(t, d, "docs/a.txt", 0, text("secret one"))
			now := save(t, d, "docs/a.txt", old.Rev, text("clean"))
			gone := save(t, d, "docs/gone.txt", 0, text("secret two"))
			must(t, commitOps(d, api.Op{Kind: api.OpDelete, ID: gone.ID, Base: gone.Rev}))
			under := save(t, d, "docs/dir/under.txt", 0, text("secret three"))
			dir, err := d.Stat(bg, "docs/dir")
			must(t, err)
			must(t, commitOps(d, api.Op{Kind: api.OpDelete, ID: dir.ID, Base: under.Rev}))
			info, err := d.Info(bg)
			must(t, err)
			draft, err := a.CreateDraft(bg, info.ID, api.DraftRequest{Name: "x", Folder: folder})
			must(t, err)
			mine, err := a.Open(bg, draft.ID)
			must(t, err)
			made, err := a.CreateToken(bg, api.TokenRequest{Label: "bot", Kind: api.AgentToken, Grants: []api.Grant{{Drive: draft.ID, Write: true}}})
			must(t, err)
			by, err := s.Account(made.Secret, "")
			must(t, err)
			bot, err := by.Open(bg, draft.ID)
			must(t, err)

			check := func() {
				t.Helper()
				is, err := bot.Stat(bg, "docs/a.txt")
				must(t, err)
				for _, e := range []api.Entry{old, gone, under} {
					if data, err := apitest.ReadAll(bg, bot, e.ID, e.Rev); api.CodeOf(err) != api.CodeNotFound {
						t.Errorf("reads rev %d of %s: %q %v", e.Rev, e.Path, data, err)
					}
					if _, err := apitest.ReadAll(bg, mine, e.ID, e.Rev); err != nil {
						t.Errorf("the owner of the drive does not: %v", err)
					}
				}
				if data, err := apitest.ReadAll(bg, bot, now.ID, now.Rev); err != nil || string(data) != "clean" {
					t.Errorf("does not read what the draft began with: %q %v", data, err)
				}
				for what, secret := range map[string]string{"secret one": old.CID, "secret two": gone.CID} {
					if r, err := bot.ReadBlock(bg, secret, 0, -1); err == nil {
						r.Close()
						t.Errorf("reads the block of %s", what)
					}
				}
				var told []any
				for _, opt := range []api.ListOptions{{Deleted: true}, {Deleted: true, Gone: "docs/gone.txt"}, {Deleted: true, Gone: "docs/dir/under.txt"}, {Deleted: true, AsOf: under.Rev}} {
					page, err := bot.List(bg, opt)
					must(t, err)
					told = append(told, page)
				}
				if s := asJSON(t, told); strings.Contains(s, "gone.txt") || strings.Contains(s, "under.txt") {
					t.Errorf("tells %s", s)
				}
				for _, op := range []api.Op{
					{Kind: api.OpRestore, ID: gone.ID, Base: gone.Rev + 1, To: "docs/back.txt"},
					{Kind: api.OpRestore, ID: under.ID, Base: under.Rev, To: "docs/back.txt"},
					{Kind: api.OpRestore, ID: old.ID, Base: is.Rev, RestoreRev: old.Rev},
				} {
					if err := commitOps(bot, op); api.CodeOf(err) != api.CodeNotFound {
						t.Errorf("restores %+v: %v", op, err)
					}
				}
			}
			check()

			// What happens in the draft it sees whole, also after an update.
			save(t, bot, "docs/a.txt", now.Rev, text("draft"))
			check()
			own := save(t, bot, "docs/own.txt", 0, text("own"))
			must(t, commitOps(bot, api.Op{Kind: api.OpDelete, ID: own.ID, Base: own.Rev}))
			save(t, d, "docs/a.txt", now.Rev, text("later"))
			_, err = a.UpdateDraft(bg, draft.ID)
			must(t, err)
			check()
			if data, err := apitest.ReadAll(bg, bot, own.ID, own.Rev); err != nil || string(data) != "own" {
				t.Errorf("does not read what it deleted: %q %v", data, err)
			}
			page, err := bot.List(bg, api.ListOptions{Deleted: true})
			must(t, err)
			if len(page.Entries) != 1 || page.Entries[0].ID != own.ID {
				t.Errorf("trash %+v", page.Entries)
			}
			for path, want := range map[string]int{"docs/a.txt": 3, "docs/gone.txt": 2, "docs/own.txt": 2} {
				if page, err := bot.History(bg, api.HistoryOptions{Path: path}); err != nil || len(page.Changes) != want {
					t.Errorf("history of %s: %+v %v", path, page.Changes, err)
				}
			}
		})
	}
}
