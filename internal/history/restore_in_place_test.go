package history

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// asked counts the requests for a plan and the entries and changes they return.
type asked struct {
	api.Drive
	requests, rows atomic.Int64
}

func (d *asked) StatID(ctx context.Context, id string) (api.Entry, error) {
	d.requests.Add(1)
	return d.Drive.StatID(ctx, id)
}

func (d *asked) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	d.requests.Add(1)
	page, err := d.Drive.List(ctx, opt)
	d.rows.Add(int64(len(page.Entries)))
	return page, err
}

func (d *asked) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	d.requests.Add(1)
	page, err := d.Drive.History(ctx, opt)
	d.rows.Add(int64(len(page.Changes)))
	return page, err
}

func (d *asked) Changes(ctx context.Context, after int64, limit int) (api.ChangePage, error) {
	d.requests.Add(1)
	page, err := d.Drive.Changes(ctx, after, limit)
	d.rows.Add(int64(len(page.Changes)))
	return page, err
}

// save writes the same text to files in folders of 50, in one commit for each per.
func (d *drive) save(folder, text string, n, per int) (seq int64) {
	d.Helper()
	revs := map[string]int64{}
	entries, err := all(d.Context(), d, api.ListOptions{Folder: folder, Recursive: true})
	if err != nil && !isGone(err) {
		d.Fatal(err)
	}
	for _, e := range entries {
		revs[e.Path] = e.Rev
	}
	var ops []api.Op
	for i := range n {
		p := fmt.Sprintf("%s/%d/%d", folder, i/50, i)
		ops = append(ops, api.Op{Kind: api.OpPut, Path: p, Base: revs[p], Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}})
	}
	for some := range slices.Chunk(ops, per) {
		seq = d.commit(some...)
	}
	return seq
}

func TestRestoreInPlaceAsksLittle(t *testing.T) {
	const n = 200
	for _, c := range []struct {
		name  string
		since func(d *drive)
	}{
		{"one file edited", func(d *drive) { d.write("docs/0/7", "new") }},
		{"every file edited", func(d *drive) { d.save("docs", "new", n, 20) }},
		{"every file deleted", func(d *drive) {
			var ops []api.Op
			for i := range n {
				e := d.entry(fmt.Sprintf("docs/%d/%d", i/50, i))
				ops = append(ops, api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev})
			}
			d.commit(ops...)
		}},
		{"the folder deleted", func(d *drive) { d.remove("docs") }},
		{"much work elsewhere", func(d *drive) {
			d.write("docs/0/7", "new")
			for i := range 2*n + 20 {
				d.write("busy", fmt.Sprint(i))
			}
		}},
	} {
		on(t, c.name, func(t *testing.T, d *drive) {
			d.save("beside", "text", 1500, 1000)
			seq := d.save("docs", "old", n, 1000)
			was, err := all(t.Context(), d, api.ListOptions{Folder: "docs", Recursive: true})
			if err != nil {
				t.Fatal(err)
			}
			c.since(d)
			m := Moment{Path: "docs", AsOf: seq}
			counted := &asked{Drive: d}
			if _, err := Restore(t.Context(), counted, m, Options{DryRun: true}); err != nil {
				t.Fatal(err)
			}
			if r, rows := counted.requests.Load(), counted.rows.Load(); r > 40 || rows > 5*n {
				t.Errorf("a plan for %d files took %d requests and %d rows", n, r, rows)
			}
			if got, err := Restore(t.Context(), d, m, Options{}); err != nil || len(got.Left) != 0 {
				t.Fatalf("%+v, %v", got, err)
			}
			is, err := all(t.Context(), d, api.ListOptions{Folder: "docs", Recursive: true})
			if err != nil || !slices.EqualFunc(was, is, func(a, b api.Entry) bool { return a.ID == b.ID && a.Path == b.Path && a.CID == b.CID }) {
				t.Errorf("got %d entries, want %d as they were, %v", len(is), len(was), err)
			}
		})
	}
}

func TestSnapshotReplayFromTheFeed(t *testing.T) {
	defer func(n int) { few = n }(few)
	few = 0
	TestSnapshotReplay(t)
}

func TestRestoreReviewRefusesALaterChange(t *testing.T) {
	for _, c := range []struct {
		name string
		do   func(d *drive)
	}{
		{"an edit", func(d *drive) { d.as(bob).write("docs/0/3", "theirs") }},
		{"a deletion", func(d *drive) { d.as(bob).remove("docs/0/3") }},
		{"a move", func(d *drive) { d.as(bob).move("docs/0/3", "theirs") }},
		{"a deleted folder", func(d *drive) { d.as(bob).remove("docs/0") }},
	} {
		for _, late := range []bool{false, true} {
			if late && c.name == "a deleted folder" {
				continue // its files get their content back in the trash
			}
			on(t, fmt.Sprintf("%s, during the commit %v", c.name, late), func(t *testing.T, d *drive) {
				seq := d.save("docs", "old", 30, 30)
				d.save("docs", "new", 30, 30)
				m := Moment{Path: "docs", AsOf: seq}
				preview, err := Restore(t.Context(), d, m, Options{DryRun: true, Review: new(string)})
				if err != nil || len(preview.Done) != 30 {
					t.Fatalf("%+v, %v", preview, err)
				}
				var on api.Drive = d
				if late {
					on = &meanwhile{Drive: d.Drive, do: func() { c.do(d) }}
				} else {
					c.do(d)
				}
				got, err := Restore(t.Context(), on, m, Options{Review: &preview.Review})
				if api.CodeOf(err) != api.CodeStale || len(got.Commits) != 0 || strings.Contains(d.tree(), `"old"`) {
					t.Errorf("%d commits, %v", len(got.Commits), err)
				}
			})
		}
	}
}

type cutOff struct {
	api.Drive
	left int
}

var errCutOff = errors.New("connection lost")

func (d *cutOff) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if d.left--; d.left < 0 {
		return api.CommitResult{}, errCutOff
	}
	return d.Drive.Commit(ctx, req)
}

func TestRestoreInPlaceAgainAfterALostConnection(t *testing.T) {
	d := newDrive(t)
	n := api.MaxOps + 100
	seq := d.save("docs", "old", n, 1000)
	want := d.count("old")
	d.save("docs", "new", n, 1000)
	m := Moment{Path: "docs", AsOf: seq, Exact: true}
	got, err := Restore(t.Context(), &cutOff{d, 1}, m, Options{})
	if !errors.Is(err, errCutOff) || len(got.Commits) != 1 || d.count("old") != api.MaxOps {
		t.Fatalf("%d commits, %d files, %v", len(got.Commits), d.count("old"), err)
	}
	got, err = Restore(t.Context(), d, m, Options{})
	if err != nil || len(got.Done) != n-api.MaxOps || d.count("old") != want {
		t.Fatalf("%d done, %d files, %v", len(got.Done), d.count("old"), err)
	}
}

// count says how many files hold a text.
func (d *drive) count(text string) (n int) {
	d.Helper()
	entries, err := all(d.Context(), d, api.ListOptions{Recursive: true})
	if err != nil {
		d.Fatal(err)
	}
	for _, e := range entries {
		if e.Kind == api.File && e.CID == api.HashBlock([]byte(text)) {
			n++
		}
	}
	return n
}

// Nothing was visible then. That is no reason to empty the folder.
func TestRestoreExactBeforeTheFolderExisted(t *testing.T) {
	mem := apitest.NewMem("test")
	open := func(a api.Actor) api.Drive { return mem.Open(apitest.Grant{Actor: a}) }
	d := &drive{t, open, open(ada)}
	seq := d.write("other", "text")
	d.write("team/plan", "text")
	before := d.tree()
	one := mem.Open(apitest.Grant{Actor: bob, Prefix: "team"})
	if got, err := Restore(t.Context(), one, Moment{Path: "team", AsOf: seq, Exact: true}, Options{}); !isGone(err) {
		t.Errorf("%+v, %v", got, err)
	}
	d.want(before)
}
