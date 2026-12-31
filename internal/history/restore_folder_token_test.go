package history

import (
	"context"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/store"
)

// A folder can leave what a token covers and come back inside another folder.
// Its own history as the token sees it does not say that it came back.
func TestExactRestoreWithAFolderToken(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	s, err := store.Open(t.TempDir(), store.Options{})
	must(err)
	t.Cleanup(func() { s.Close() })
	first, err := s.Setup(ctx, ada.Name, "laptop")
	must(err)
	boss, err := s.Account(first.Secret, "")
	must(err)
	for name, after := range map[string]func(d *drive){
		"back in another folder": func(d *drive) {
			d.write("old/c.md", "c\n")
			d.move("work/notes", "old/notes")
			d.move("old", "work/old")
			d.write("work/old/notes/new.md", "new\n")
			d.remove("work/old/notes")
		},
		"back in a folder it held": func(d *drive) {
			d.write("work/notes/sub/b.md", "b\n")
			d.write("old/c.md", "c\n")
			d.move("work/notes", "notes")
			d.move("notes/sub", "old/sub")
			d.move("old", "work/old")
			d.move("notes", "work/old/sub/notes")
			d.write("work/old/sub/notes/new.md", "new\n")
			d.remove("work/old/sub/notes")
		},
	} {
		t.Run(name, func(t *testing.T) {
			info, err := boss.CreateDrive(ctx, name)
			must(err)
			whole, err := boss.Open(ctx, info.ID)
			must(err)
			d := &drive{T: t, Drive: whole}
			d.write("work/notes/a.md", "a\n")
			then := d.write("work/c.md", "c\n")
			before := d.tree()
			after(d)
			token, err := boss.CreateToken(ctx, api.TokenRequest{Kind: api.AgentToken, Label: "helper", Grants: []api.Grant{{Drive: info.ID, Folder: "work", Write: true}}})
			must(err)
			helper, err := s.Account(token.Secret, "")
			must(err)
			work, err := helper.Open(ctx, info.ID)
			must(err)
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			r, err := Restore(ctx, work, Moment{Path: "work", AsOf: then, Exact: true}, Options{Deletes: api.GuardMeant})
			if err != nil {
				t.Fatal(err)
			}
			if got := d.tree(); got != before {
				t.Errorf("got\n%swant\n%sdone %s\nleft %s", got, before, steps(r.Done), steps(r.Left))
			}
		})
	}
}
