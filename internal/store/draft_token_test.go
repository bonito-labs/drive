package store

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// What the drive takes out of a folder is gone from the drafts of the folder in
// the same moment, for everybody who may see only that folder.
func TestFolderTokenLosesSightInDrafts(t *testing.T) {
	move := func(t *testing.T, d api.Drive, p, to string) {
		t.Helper()
		e, err := d.Stat(bg, p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: to}}}); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(t *testing.T, d api.Drive, p string) int64 {
		t.Helper()
		e, err := d.Stat(bg, p)
		if err != nil {
			t.Fatal(err)
		}
		done, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpDelete, ID: e.ID, Base: e.Rev}}})
		if err != nil {
			t.Fatal(err)
		}
		return done.Seq
	}
	for name, out := range map[string]func(t *testing.T, d, draft api.Drive, id string){
		"moved":                 func(t *testing.T, d, _ api.Drive, _ string) { move(t, d, "shared/in/secret.txt", "private/secret.txt") },
		"moved with its folder": func(t *testing.T, d, _ api.Drive, _ string) { move(t, d, "shared/in", "private/in") },
		"moved, then deleted": func(t *testing.T, d, _ api.Drive, _ string) {
			move(t, d, "shared/in/secret.txt", "private/secret.txt")
			remove(t, d, "private/secret.txt")
		},
		"moved in the draft first": func(t *testing.T, d, draft api.Drive, _ string) {
			move(t, draft, "shared/in/secret.txt", "shared/else/secret.txt")
			move(t, d, "shared/in/secret.txt", "private/secret.txt")
		},
		"deleted in the draft first": func(t *testing.T, d, draft api.Drive, _ string) {
			remove(t, draft, "shared/in/secret.txt")
			move(t, d, "shared/in/secret.txt", "private/secret.txt")
		},
		"deleted, then restored elsewhere": func(t *testing.T, d, _ api.Drive, id string) {
			rev := remove(t, d, "shared/in/secret.txt")
			if _, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpRestore, ID: id, Base: rev, To: "private/secret.txt"}}}); err != nil {
				t.Fatal(err)
			}
		},
		"behind many changes": func(t *testing.T, d, _ api.Drive, _ string) {
			move(t, d, "shared/in/secret.txt", "private/secret.txt")
			for range 3 {
				var ops []api.Op
				for range 500 { // more than are looked through
					ops = append(ops, api.Op{Kind: api.OpMkdir, Path: "other/" + api.NewKey()})
				}
				if _, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops}); err != nil {
					t.Fatal(err)
				}
			}
		},
	} {
		for _, on := range []string{"drive", "draft"} {
			t.Run(name+", token for the "+on, func(t *testing.T) {
				s, a, d := owned(t, t.TempDir(), time.Now)
				defer s.Close()
				secret := save(t, d, "shared/in/secret.txt", 0, send(t, d, []byte("canary")))
				save(t, d, "shared/a.txt", 0, send(t, d, []byte("a")))
				info, err := d.Info(bg)
				if err != nil {
					t.Fatal(err)
				}
				made, err := a.CreateDraft(bg, info.ID, api.DraftRequest{Name: "x", Folder: "shared"})
				if err != nil {
					t.Fatal(err)
				}
				grant := api.Grant{Drive: made.ID, Write: true}
				if on == "drive" {
					grant = api.Grant{Drive: info.ID, Folder: "shared", Write: true}
				}
				token, err := a.CreateToken(bg, api.TokenRequest{Label: "bot", Kind: api.AgentToken, Grants: []api.Grant{grant}})
				if err != nil {
					t.Fatal(err)
				}
				bot, err := s.Account(token.Secret, "")
				if err != nil {
					t.Fatal(err)
				}
				opened, err := bot.Open(bg, made.ID)
				if err != nil {
					t.Fatal(err)
				}
				if data, err := apitest.ReadAll(bg, opened, secret.ID, secret.Rev); err != nil || string(data) != "canary" {
					t.Fatalf("before: %q %v", data, err)
				}
				mine, err := a.Open(bg, made.ID)
				if err != nil {
					t.Fatal(err)
				}
				out(t, d, mine, secret.ID)
				for _, rev := range []int64{0, secret.Rev} {
					if data, err := apitest.ReadAll(bg, opened, secret.ID, rev); api.CodeOf(err) != api.CodeNotFound {
						t.Errorf("read revision %d: %q %v", rev, data, err)
					}
				}
				page, err := opened.List(bg, api.ListOptions{Recursive: true, Deleted: true})
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range page.Entries {
					if e.ID == secret.ID && !e.Deleted {
						t.Errorf("listed at %s", e.Path)
					}
				}
				drafts, err := bot.ReviewDraft(bg, made.ID)
				if err != nil {
					t.Fatal(err)
				}
				if said, _ := json.Marshal([]any{page, drafts}); strings.Contains(string(said), "private") {
					t.Errorf("tells where it went: %s", said)
				}
				all, err := bot.Drives(bg)
				if err != nil || len(all) != 1 && on == "drive" {
					t.Errorf("drives: %v %v", all, err)
				}
			})
		}
	}
}

func TestNoTokenForAFolderOfADraftOfMore(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), time.Now)
	defer s.Close()
	save(t, d, "shared/in/a.txt", 0, send(t, d, []byte("a")))
	info, err := d.Info(bg)
	if err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"", "shared"} {
		draft, err := a.CreateDraft(bg, info.ID, api.DraftRequest{Name: "x" + folder, Folder: folder})
		if err != nil {
			t.Fatal(err)
		}
		ask := func(folder string) (api.NewToken, error) {
			return a.CreateToken(bg, api.TokenRequest{Label: "bot", Kind: api.AgentToken, Grants: []api.Grant{{Drive: draft.ID, Folder: folder}}})
		}
		if _, err := ask("shared/in"); api.CodeOf(err) != api.CodeInvalid || !strings.Contains(err.Error(), "Make a draft of the folder") {
			t.Errorf("draft of %q: %v", folder, err)
		}
		made, err := ask(folder)
		if err != nil {
			t.Fatal(err)
		}
		in, err := d.Stat(bg, "shared/in")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.write(bg, func(t *txn) error { // as an earlier version made them
			return t.exec(`UPDATE grants SET folder = ?, path = 'shared/in' WHERE token = ?`, in.ID, made.Info.ID)
		}); err != nil {
			t.Fatal(err)
		}
		bot, err := s.Account(made.Secret, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bot.Open(bg, draft.ID); api.CodeOf(err) != api.CodeNotFound {
			t.Errorf("draft of %q: an old token opens it: %v", folder, err)
		}
		if all, err := bot.Drives(bg); err != nil || len(all) != 0 {
			t.Errorf("draft of %q: %v %v", folder, all, err)
		}
	}
}
