package history

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestUndoInACrowd(t *testing.T)           { crowds(t, "") }
func TestUndoInACrowdSeenInPart(t *testing.T) { crowds(t, "x") }

// crowds lets three people and two agent sessions write, move, delete and
// restore a few files, and undoes some of it, with access to all of the drive
// or to one folder. Every text is written once, so it shows whose work is there.
func crowds(t *testing.T, prefix string) {
	ctx := context.Background()
	second := api.Actor{User: "u1", Name: "Ada", Label: "Claude Code", Session: "s2"}
	actors := []api.Actor{robot, second, bob, {User: "u3", Name: "Eve"}}
	days := 4000
	if testing.Short() {
		days /= 8
	}
	if more, err := strconv.Atoi(os.Getenv("BONITO_TEST_DAYS")); err == nil {
		days = more
	}
	for day := range days {
		r := rand.New(rand.NewPCG(uint64(day), 7))
		mem := apitest.NewMem("test")
		d := &drive{T: t, open: func(a api.Actor) api.Drive { return mem.Open(apitest.Grant{Actor: a}) }}
		d.Drive = d.open(ada)
		authors, restored := map[string]api.Actor{}, false
		for n := range 4 + r.IntN(14) {
			restored = someone(ctx, r, d, actors[r.IntN(len(actors))], n, authors) || restored
		}
		info, err := d.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Stat(ctx, "x"); info.Seq == 0 || prefix != "" && err != nil {
			continue
		}
		selection := []Selection{{Session: "s1"}, {Session: "s2"}, {User: bob.User}, {Session: "s1", Folder: "x"}, {Seqs: []int64{1 + r.Int64N(info.Seq)}}}[r.IntN(5)]
		view := mem.Open(apitest.Grant{Actor: ada, Prefix: prefix})
		// The whole drive, whatever the one who undoes can see of it.
		state := func() string {
			page, err := d.List(ctx, api.ListOptions{Recursive: true})
			if err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			for _, e := range page.Entries {
				fmt.Fprintf(&out, "%s %s %v %s\n", e.ID, e.Path, e.Exec, e.CID)
			}
			return out.String()
		}
		before := state()
		var result Result
		undo := func(s Selection, dry bool) (Result, bool) {
			result, err = Undo(ctx, view, s, Options{DryRun: dry})
			if err != nil && api.CodeOf(err) != api.CodeNotFound {
				t.Fatalf("day %d: %+v: %v\n%s", day, s, err, before)
			}
			return result, err == nil
		}
		fail := func(what string) {
			t.Helper()
			d.log()
			t.Fatalf("day %d: %+v: %s\nbefore\n%s\nnow\n%s\n%v\n%v", day, selection, what, before, state(), result.Done, result.Left)
		}
		dry, ok := undo(selection, true)
		if !ok {
			continue // a commit that is not visible
		}
		if state() != before {
			fail("a dry run changed something")
		}
		first, _ := undo(selection, false)
		after := state()
		if fmt.Sprint(dry.Done, dry.Left) != fmt.Sprint(first.Done, first.Left) {
			fail(fmt.Sprint("the dry run said ", dry.Done, dry.Left))
		}
		if len(first.Done) > 0 != (len(first.Commits) > 0) {
			fail(fmt.Sprint("commits ", first.Commits))
		}
		for text, by := range authors {
			theirs := selection.Session != "" && by.Session != selection.Session || selection.User != "" && by.User != selection.User
			if cid := contentOf([]byte(text)).cid; theirs && !restored && strings.Contains(before, cid) && !strings.Contains(after, cid) {
				fail("lost " + text + " by " + who(by))
			}
		}
		if undo(selection, false); state() != after && len(first.Left) == 0 {
			fail("a second undo changed something")
		}
		if len(first.Commits) == 0 || state() != after {
			continue
		}
		redo, _ := undo(Selection{Seqs: first.Commits}, false)
		if state() != before {
			fail("undoing the undo did not bring everything back")
		}
		if undo(Selection{Seqs: redo.Commits}, false); state() != after {
			fail("undoing it a third time gave something else")
		}
	}
}

// TestRestoreInACrowd takes the drive or a folder back to a random moment.
func TestRestoreInACrowd(t *testing.T) {
	ctx := context.Background()
	actors := []api.Actor{ada, robot, bob}
	days := 4000
	if testing.Short() {
		days /= 8
	}
	if more, err := strconv.Atoi(os.Getenv("BONITO_TEST_DAYS")); err == nil {
		days = more
	}
	clean, left := 0, 0
	for day := range days {
		r := rand.New(rand.NewPCG(uint64(day), 11))
		mem := apitest.NewMem("test")
		d := &drive{T: t, open: func(a api.Actor) api.Drive { return mem.Open(apitest.Grant{Actor: a}) }}
		d.Drive = d.open(ada)
		// What is in the folder, or in the whole drive.
		state := func(folder string) map[string]string {
			page, err := d.List(ctx, api.ListOptions{Recursive: true})
			if err != nil {
				t.Fatal(err)
			}
			is := map[string]string{}
			for _, e := range page.Entries {
				if folder == "" || strings.HasPrefix(e.Path, folder+"/") || e.Path == folder {
					is[e.Path] = fmt.Sprint(e.ID, e.Exec, e.CID)
				}
			}
			return is
		}
		m := Moment{Path: []string{"", "", "x", "x/z", "y"}[r.IntN(5)], Exact: r.IntN(3) > 0}
		was := []map[string]string{{}}
		for n := range 4 + r.IntN(14) {
			someone(ctx, r, d, actors[r.IntN(len(actors))], n, map[string]api.Actor{})
			info, err := d.Info(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if info.Seq == int64(len(was)) {
				was = append(was, state(m.Path))
			}
		}
		if len(was) < 3 {
			continue
		}
		m.AsOf = 1 + r.Int64N(int64(len(was)-2))
		before := state("")
		dry, dryErr := Restore(ctx, d, m, Options{DryRun: true})
		if len(state("")) != len(before) {
			t.Fatal("a dry run changed something")
		}
		result, err := Restore(ctx, d, m, Options{})
		fail := func(what string) {
			t.Helper()
			d.log()
			t.Fatalf("day %d: %+v: %s\nthen\n%v\nbefore\n%v\nnow\n%v\n%v\n%v", day, m, what, was[m.AsOf], before, state(""), result.Done, result.Left)
		}
		if fmt.Sprint(dryErr) != fmt.Sprint(err) || fmt.Sprint(dry.Done, dry.Left) != fmt.Sprint(result.Done, result.Left) {
			fail(fmt.Sprint("the dry run said ", dryErr, dry.Done, dry.Left))
		}
		if code := api.CodeOf(err); code == api.CodeNotFound || code == api.CodeInvalid {
			continue
		} else if err != nil {
			fail(err.Error())
		}
		if len(result.Left) > 0 {
			left++
			if m.Exact && m.Path == "" {
				fail("nothing should be in the way")
			}
		} else {
			clean++
			now := state(m.Path)
			for path, then := range was[m.AsOf] {
				if now[path] != then {
					fail(path + " is not as it was")
				}
			}
			if m.Exact && len(now) != len(was[m.AsOf]) {
				fail("something is there that was not")
			}
		}
		if len(result.Commits) > 0 {
			if _, err := Undo(ctx, d, Selection{Seqs: result.Commits}, Options{}); err != nil || fmt.Sprint(state("")) != fmt.Sprint(before) {
				fail(fmt.Sprint("undoing it did not bring everything back ", err))
			}
		}
	}
	t.Logf("%d clean, %d with something left", clean, left)
	if clean < days/3 {
		t.Fatalf("only %d clean restores", clean)
	}
}

// someone makes one random change, if it is allowed, and says if that was a restore.
func someone(ctx context.Context, r *rand.Rand, d *drive, who api.Actor, n int, authors map[string]api.Actor) bool {
	a := d.open(who)
	path := func() string {
		return []string{"", "x/", "y/", "x/z/", "X2/"}[r.IntN(5)] + []string{"a.txt", "b.txt", "c.bin", "A.txt"}[r.IntN(4)]
	}
	list := func(o api.ListOptions, kind api.Kind) (api.Entry, bool) {
		page, err := a.List(ctx, o)
		if err != nil {
			d.Fatal(err)
		}
		var some []api.Entry
		for _, e := range page.Entries {
			if kind == "" || e.Kind == kind {
				some = append(some, e)
			}
		}
		if len(some) == 0 {
			return api.Entry{}, false
		}
		return some[r.IntN(len(some))], true
	}
	var op api.Op
	ok := true
	switch r.IntN(8) {
	case 0, 1, 2:
		p, text := path(), ""
		if r.IntN(8) > 0 {
			text = fmt.Sprintf("line %d\n", n)
			authors[text] = who
		}
		old, _ := a.Stat(ctx, p)
		op = api.Op{Kind: api.OpPut, Path: p, Base: old.Rev, Exec: old.Exec, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}
	case 3:
		var e api.Entry
		if e, ok = list(api.ListOptions{Recursive: true}, api.File); ok {
			data, err := apitest.ReadAll(ctx, a, e.ID, e.Rev)
			if err != nil {
				d.Fatal(err)
			}
			op = api.Op{Kind: api.OpPut, Path: e.Path, Base: e.Rev, Exec: !e.Exec, Content: &api.Content{Size: int64(len(data)), Inline: data}}
		}
	case 4:
		var e api.Entry
		e, ok = list(api.ListOptions{Recursive: true}, "")
		if op = (api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev}); e.Kind == api.Folder {
			info, err := a.Info(ctx)
			if err != nil {
				d.Fatal(err)
			}
			op.Base = info.Seq
		}
	case 5, 6:
		var e api.Entry
		e, ok = list(api.ListOptions{Recursive: true}, "")
		to := path()
		if e.Kind == api.Folder {
			to = []string{"x", "y", "x/z", "X2", "y/x", "w", "X"}[r.IntN(7)]
		}
		op = api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: to}
	case 7:
		var e api.Entry
		e, ok = list(api.ListOptions{Deleted: true}, "")
		op = api.Op{Kind: api.OpRestore, ID: e.ID, Base: e.Rev}
	}
	if !ok {
		return false
	}
	_, err := a.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}})
	return err == nil && op.Kind == api.OpRestore
}
