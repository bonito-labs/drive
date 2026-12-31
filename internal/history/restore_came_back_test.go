package history

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/store"
)

// A file can leave what a token covers and come back inside another folder
// without a change to the file that the token sees. An exact restore must not
// trash it with that folder and say nothing.
func TestExactRestoreKeepsWhatCameBackInANewFolder(t *testing.T) {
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
	const (
		notes = "work/\nwork/notes/\nwork/notes/a.md \"a\\n\"\nwork/notes/sub/\nwork/notes/sub/b.md \"b\\n\"\n"
		back  = "moved work/notes, deleted work/old, deleted work/old/c.md"
		edits = "reverted work/notes/a.md, moved work/notes/sub, deleted work/old, deleted work/old/c.md"
	)
	for _, c := range []struct {
		name, path       string
		play             func(d *drive) (then int64)
		tree, done, left string // for the token
		unlike           bool   // the owner can put more back
	}{
		{name: "with its folder", path: "work", play: func(d *drive) int64 {
			d.write("work/notes/a.md", "a\n")
			then := d.write("work/notes/sub/b.md", "b\n")
			d.write("old/c.md", "c\n")
			d.move("work/notes", "old/notes")
			d.move("old", "work/old")
			return then
		}, tree: notes, done: back},
		{name: "beside its folder", path: "work", play: func(d *drive) int64 {
			d.write("work/notes/a.md", "a\n")
			then := d.write("work/notes/sub/b.md", "b\n")
			d.write("old/c.md", "c\n")
			d.move("work/notes", "secret")
			d.move("secret/a.md", "old/a.md")
			d.write("old/a.md", "edited\n")
			d.move("secret/sub", "old/sub")
			d.move("old", "work/old")
			d.move("secret", "work/notes")
			return then
		}, tree: notes, done: edits},
		{name: "without its folder", path: "work", play: func(d *drive) int64 {
			d.write("work/notes/a.md", "a\n")
			then := d.write("work/notes/sub/b.md", "b\n")
			d.write("old/c.md", "c\n")
			d.move("work/notes", "secret")
			d.move("secret/a.md", "old/a.md")
			d.move("secret/sub", "old/sub")
			d.move("old", "work/old")
			return then
		}, tree: "secret/\nwork/\nwork/old/\nwork/old/a.md \"a\\n\"\nwork/old/c.md \"c\\n\"\nwork/old/sub/\nwork/old/sub/b.md \"b\\n\"\n",
			left: "left work/notes, left work/old, left work/old/a.md, left work/old/c.md, left work/old/sub", unlike: true},
		{name: "from a folder that had moved in", path: "work/notes", play: func(d *drive) int64 {
			d.write("work/notes/a.md", "a\n")
			d.write("old/sub/b.md", "b\n")
			then := d.move("old", "work/old")
			d.move("work/old", "work/notes/old")
			return then
		}, tree: "work/\nwork/notes/\nwork/notes/a.md \"a\\n\"\nwork/old/\nwork/old/sub/\nwork/old/sub/b.md \"b\\n\"\n", done: "moved work/old"},
	} {
		for _, who := range []string{"owner", "token"} {
			t.Run(c.name+"/"+who, func(t *testing.T) {
				info, err := boss.CreateDrive(ctx, c.name+" "+who)
				must(err)
				whole, err := boss.Open(ctx, info.ID)
				must(err)
				d := &drive{T: t, Drive: whole}
				then := c.play(d)
				as, tree, done, left := whole, c.tree, c.done, c.left
				if who == "token" {
					token, err := boss.CreateToken(ctx, api.TokenRequest{Kind: api.AgentToken, Label: "helper", Grants: []api.Grant{{Drive: info.ID, Folder: "work", Write: true}}})
					must(err)
					helper, err := s.Account(token.Secret, "")
					must(err)
					as, err = helper.Open(ctx, info.ID)
					must(err)
				} else if c.unlike {
					tree, done, left = notes, "moved work/notes, moved work/notes/a.md, moved work/notes/sub, deleted work/old, deleted work/old/c.md", ""
				}
				m := Moment{Path: c.path, AsOf: then, Exact: true}
				before := d.tree()
				dry, err := Restore(ctx, as, m, Options{DryRun: true})
				must(err)
				if d.tree() != before {
					t.Fatal("a dry run changed something")
				}
				r, err := Restore(ctx, as, m, Options{Deletes: api.GuardMeant})
				must(err)
				if got := d.tree(); got != tree || steps(r.Done) != done || steps(r.Left) != left {
					t.Errorf("got\n%sdone %s\nleft %s\nwant\n%sdone %s\nleft %s", got, steps(r.Done), steps(r.Left), tree, done, left)
				}
				if said, did := fmt.Sprint(dry.Done, dry.Left), fmt.Sprint(r.Done, r.Left); said != did {
					t.Errorf("the preview said\n%s\nand it did\n%s", said, did)
				} else if who == "token" && strings.Contains(did, "secret") {
					t.Errorf("named a folder outside: %s", did)
				}
			})
		}
	}
}
