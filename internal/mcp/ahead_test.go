package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// lookups counts requests, and holds back each lookup until together of them wait.
type lookups struct {
	api.Drive
	together int
	stat     func(p string) error
	batch    func(blocks [][]byte) ([][]byte, error)

	mu                                sync.Mutex
	waiting, most                     int
	full                              chan struct{}
	stats, manifests, blocks, batches int
	reads                             []api.Read
}

func (d *lookups) reset(together int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.together, d.full = together, make(chan struct{})
	d.waiting, d.most, d.stats, d.manifests, d.blocks, d.batches = 0, 0, 0, 0, 0, 0
}

func (d *lookups) Stat(ctx context.Context, p string) (api.Entry, error) {
	d.mu.Lock()
	d.stats++
	d.waiting++
	d.most = max(d.most, d.waiting)
	full := d.full
	if d.waiting == d.together {
		close(full)
		d.together = 0
	}
	hold := d.together > 0
	d.mu.Unlock()
	if hold {
		select {
		case <-full:
		case <-time.After(time.Second):
			d.mu.Lock()
			d.together = 0 // they come one by one
			d.mu.Unlock()
		}
	}
	defer func() { d.mu.Lock(); d.waiting--; d.mu.Unlock() }()
	if d.stat != nil {
		if err := d.stat(p); err != nil {
			return api.Entry{}, err
		}
	}
	return d.Drive.Stat(ctx, p)
}

func (d *lookups) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	d.mu.Lock()
	d.manifests++
	d.mu.Unlock()
	return d.Drive.Manifest(ctx, id, rev)
}

func (d *lookups) ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	d.mu.Lock()
	d.blocks++
	d.mu.Unlock()
	return d.Drive.ReadBlock(ctx, hash, offset, length)
}

func (d *lookups) ReadBlocks(ctx context.Context, hashes []string) ([][]byte, error) {
	d.mu.Lock()
	d.batches++
	d.mu.Unlock()
	got, err := api.ReadBlocks(ctx, d.Drive, hashes)
	if d.batch != nil && err == nil {
		return d.batch(got)
	}
	return got, err
}

func (d *lookups) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	d.reads = req.Reads
	return d.Drive.Commit(ctx, req)
}

func TestChangesLookUpTheirFilesTogether(t *testing.T) {
	const files, removed = 100, 20 // a person has to approve larger deletes
	for _, on := range twoWriters {
		t.Run(on.name, func(t *testing.T) {
			d, w := on.open(t)
			var ops []api.Op
			var edits, made []in
			var gone []string
			for i := range files {
				p := fmt.Sprintf("d%d/f%d.txt", i%7, i)
				ops = append(ops, putOp(p, fmt.Sprintf("file %d\nmatte\n", i)))
				edits = append(edits, in{"action": "edit", "path": p, "old_text": "matte", "new_text": "foil"})
				made = append(made, in{"action": "write", "path": "new/" + p, "content": "new\n"})
				if i < removed {
					gone = append(gone, p)
				}
			}
			commit(t, d, ops...)
			seen := &lookups{Drive: w}
			a := connect(t, seen)
			for _, tc := range []struct {
				tool           string
				args           in
				files, batches int
			}{
				{"change", in{"changes": edits}, files, 2},
				{"change", in{"changes": made}, files, 0},
				{"delete", in{"paths": gone}, removed, 0},
			} {
				seen.reset(maxLookups)
				a.ok(tc.tool, tc.args, fmt.Sprintf(" %d files", tc.files))
				want(t, seen.most, maxLookups)
				want(t, seen.stats, tc.files)
				want(t, seen.batches, tc.batches)
				want(t, seen.manifests+seen.blocks, 0)
			}
			want(t, content(t, d, "new/d1/f1.txt"), "new\n")
			want(t, content(t, d, "d1/f1.txt"), "(not_found)")
		})
	}
}

// The error is that of the first change that fails, whichever is known first.
func TestTheFirstFailedChangeIsReported(t *testing.T) {
	d, w := fileWriters()
	for i := range 20 {
		put(t, d, fmt.Sprintf("f%d", i), "one\n")
	}
	edit := func(p, old string) in { return in{"action": "edit", "path": p, "old_text": old, "new_text": "two"} }
	seen := &lookups{Drive: w}
	a := connect(t, seen)
	for _, tc := range []struct {
		name    string
		changes []in
		slow    string // this one answers last
		down    string // this one fails otherwise
		want    string
	}{
		{"two are missing", []in{edit("f0", "one"), edit("gone1", "one"), edit("f1", "one"), edit("gone2", "one")}, "gone1", "", "Change 2 (edit gone1): There is nothing at gone1"},
		{"missing, then no answer", []in{edit("f0", "one"), edit("gone1", "one"), edit("f1", "one")}, "gone1", "f1", "Change 2 (edit gone1): There is nothing at gone1"},
		{"no answer, then missing", []in{{"action": "write", "path": "new", "content": "x"}, edit("f1", "one"), edit("gone1", "one")}, "f1", "f1", "Change 2 (edit f1): The link is down."},
		{"wrong text, then missing", []in{edit("f0", "none"), edit("gone1", "one")}, "f0", "", "Change 1 (edit f0): f0: "},
		{"bad path, then missing", []in{edit("f0", "one"), edit("a/../..", "one"), edit("gone1", "one")}, "", "", "Change 2 (edit a/../..)"},
		{"missing, then a bad path", []in{edit("gone1", "one"), edit("a/../..", "one")}, "gone1", "", "Change 1 (edit gone1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen.stat = func(p string) error {
				if p == tc.slow {
					time.Sleep(20 * time.Millisecond)
				}
				if p == tc.down {
					return api.Errorf(api.CodeUnavailable, "The link is down.")
				}
				return nil
			}
			for range 5 {
				a.refused("change", in{"changes": tc.changes}, "Nothing was changed. "+tc.want)
			}
			want(t, content(t, d, "f0"), "one\n")
		})
	}
	// A drive that is away is not waited for again.
	seen.stat = func(p string) error {
		if p == "f1" {
			return api.Errorf(api.CodeUnavailable, "The link is down.")
		}
		return nil
	}
	seen.reset(0)
	a.refused("change", in{"changes": []in{edit("f0", "one"), edit("f1", "one")}}, "The link is down.")
	want(t, seen.stats, 2)
	want(t, seen.batches+seen.manifests, 0)

	seen.stat = nil
	paths := []string{"gone"}
	for i := range 200 {
		paths = append(paths, fmt.Sprint("x", i))
	}
	seen.reset(0)
	a.refused("delete", in{"paths": paths}, "Change 1 (delete gone)")
	if seen.stats > 5*maxLookups {
		t.Errorf("%d lookups after the first one failed", seen.stats)
	}
}

// Whatever is wrong with the texts that came together, each file is read anew.
func TestEditsWithoutTextsReadTogether(t *testing.T) {
	for name, batch := range map[string]func([][]byte) ([][]byte, error){
		"refused":   func([][]byte) ([][]byte, error) { return nil, api.Errorf(api.CodeNotFound, "Nothing here.") },
		"cut short": func(got [][]byte) ([][]byte, error) { return got[:1], nil },
		"hidden":    func(got [][]byte) ([][]byte, error) { return make([][]byte, len(got)), nil },
		"damaged": func(got [][]byte) ([][]byte, error) {
			for i := range got {
				got[i] = append(slices.Clone(got[i]), '!')
			}
			return got, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			d, w := fileWriters()
			large := strings.Repeat("a line\n", api.MaxInline/7+1)
			commit(t, d, putOp("a", "matte a\n"), putOp("same1", "matte\n"), putOp("same2", "matte\n"), putOp("empty", ""))
			put(t, d, "large", large+"matte\n")
			a := connect(t, &lookups{Drive: w, batch: batch})
			var all []in
			for _, p := range []string{"a", "same1", "large", "same2", "a"} {
				old, new := "matte", "foil"
				if len(all) == 4 {
					old, new = "foil", "silk"
				}
				all = append(all, in{"action": "edit", "path": p, "old_text": old, "new_text": new})
			}
			a.ok("change", in{"changes": all}, "Edited a, rev", "(2 edits)", "Edited same2, rev")
			want(t, content(t, d, "a"), "silk a\n")
			want(t, content(t, d, "same1"), "foil\n")
			want(t, content(t, d, "same2"), "foil\n")
			want(t, content(t, d, "large"), large+"foil\n")
			a.refused("change", in{"changes": []in{all[4], {"action": "edit", "path": "empty", "old_text": "x", "new_text": "y"}}}, "Change 1 (edit a)")
		})
	}
}

// Someone else gets in after the lookups and before the texts are read.
func TestFilesChangedAfterTheLookups(t *testing.T) {
	edits := in{"changes": []in{
		{"action": "edit", "path": "a", "old_text": "matte", "new_text": "foil"},
		{"action": "edit", "path": "b", "old_text": "matte", "new_text": "foil"},
	}}
	for _, on := range twoWriters {
		t.Run(on.name, func(t *testing.T) {
			d, w := on.open(t)
			source := put(t, d, "source", "read by the agent\n")
			put(t, d, "a", readText)
			put(t, d, "b", readText)
			seen := &lookups{Drive: w}
			a := connect(t, seen)
			a.ok("read", in{"path": "source"})
			during := func(f func()) {
				seen.batch = func(got [][]byte) ([][]byte, error) {
					seen.batch = nil
					f()
					return got, nil
				}
			}
			during(func() { put(t, d, "b", nextText) })
			a.ok("change", edits)
			want(t, content(t, d, "a"), sentText)
			want(t, content(t, d, "b"), bothText)
			want(t, seen.reads, []api.Read{{ID: source.ID, Rev: source.Rev}})

			put(t, d, "a", readText)
			put(t, d, "b", readText)
			during(func() { commit(t, d, api.Op{Kind: api.OpDelete, Path: "b"}) })
			a.refused("change", edits, "Nothing was changed. Change 2 (edit b)", "deleted")
			want(t, content(t, d, "a"), readText)
			want(t, content(t, d, "b"), "(not_found)")
		})
	}
}

func TestLookupsStayInsideTheAccess(t *testing.T) {
	m := apitest.NewMem("test")
	d := m.Open(ada)
	commit(t, d, putOp("mine/a", "matte\n"), putOp("mine/b", "matte\n"), putOp("theirs/c", "matte\n"))
	edits := []in{}
	for _, p := range []string{"mine/a", "mine/b", "theirs/c"} {
		edits = append(edits, in{"action": "edit", "path": p, "old_text": "matte", "new_text": "foil"})
	}
	a := connect(t, m.Open(apitest.Grant{Actor: bot.Actor, Prefix: "mine"}))
	a.refused("change", in{"changes": edits}, "Change 3 (edit theirs/c)", "nothing at theirs/c")
	want(t, content(t, d, "mine/a"), "matte\n")
	a.ok("change", in{"changes": edits[:2]})
	want(t, content(t, d, "mine/b"), "foil\n")

	seen := &lookups{Drive: m.Open(apitest.Grant{Actor: bot.Actor, ReadOnly: true})}
	c := &call{Context: t.Context(), d: seen, s: newSession("s", "")}
	if _, err := c.change([]changeItem{{Action: "delete", Path: "mine/a"}, {Action: "delete", Path: "mine/b"}}, ""); api.CodeOf(err) != api.CodeForbidden {
		t.Fatal(err)
	}
	want(t, seen.stats, 0)
}

func TestCancelDuringTheLookups(t *testing.T) {
	d, w := fileWriters()
	var items []changeItem
	for i := range 100 {
		p := fmt.Sprint("f", i)
		put(t, d, p, "one\n")
		items = append(items, changeItem{Action: "delete", Path: p})
	}
	ctx, cancel := context.WithCancel(t.Context())
	seen := &lookups{Drive: w}
	seen.stat = func(string) error { cancel(); return ctx.Err() }
	c := &call{Context: ctx, d: seen, s: newSession("s", "")}
	if _, err := c.change(items, ""); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if seen.stats > 2*maxLookups {
		t.Errorf("%d lookups after it was cancelled", seen.stats)
	}
	want(t, content(t, d, "f0"), "one\n")
}

func TestTheServerLooksUpItsOwnFilesOneByOne(t *testing.T) {
	d, w := fileWriters()
	commit(t, d, putOp("a", "matte\n"), putOp("b", "matte\n"))
	seen := &lookups{Drive: w}
	s := httptest.NewServer(Handler(func(*http.Request) (api.Drive, error) { return seen, nil }))
	defer s.Close()
	a, err := dial(t, s, "", "x", "")
	if err != nil {
		t.Fatal(err)
	}
	a.ok("change", in{"changes": []in{
		{"action": "edit", "path": "a", "old_text": "matte", "new_text": "foil"},
		{"action": "edit", "path": "b", "old_text": "matte", "new_text": "foil"},
	}}, "Edited b")
	want(t, seen.most, 1)
	want(t, seen.batches, 0)
	want(t, content(t, d, "b"), "foil\n")
}
