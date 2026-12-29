package history

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// oldServer answers like one from before api.Gone.
type oldServer struct{ api.Drive }

func (d oldServer) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	opt.Gone = ""
	return d.Drive.List(ctx, opt)
}

// A name can be used again, and the later file can go with its folder. A restore
// by path must never bring back the earlier one then and say that it worked.
func TestRestoreOfAReusedName(t *testing.T) {
	put := func(path, text string) api.Op {
		return api.Op{Kind: api.OpPut, Path: path, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}
	}
	reuse := func(d *drive) {
		d.write("a/p", "old")
		d.remove("a/p")
		d.write("a/p", "new")
	}
	for _, c := range []struct {
		name   string
		change func(d *drive)
		listed int    // how many the refusal names, 0 when it works
		want   string // the tree after it worked
		older  bool   // a server from before Gone refuses too
	}{
		{"deleted twice by itself", func(d *drive) { reuse(d); d.remove("a/p") }, 0, "a/\na/p \"new\"\n", false},
		{"the later one went with its folder", func(d *drive) { reuse(d); d.remove("a"); d.write("a/q", "q") }, 2, "", true},
		{"and an empty folder of that name went after it", func(d *drive) {
			reuse(d)
			d.remove("a")
			d.write("a/q", "q")
			d.remove("a")
			d.write("a/r", "r")
		}, 2, "", true},
		{"the later one came with a folder that was renamed", func(d *drive) {
			d.write("a/p", "old")
			d.remove("a/p")
			d.remove("a")
			d.write("b/p", "new")
			d.move("b", "a")
			d.remove("a")
			d.write("a/q", "q")
		}, 2, "", true},
		{"written and deleted in one commit", func(d *drive) {
			d.write("a/p", "old")
			d.remove("a/p")
			d.commit(put("a/p", "new"), api.Op{Kind: api.OpDelete, Path: "a", Base: d.seq()})
			d.write("a/q", "q")
		}, 2, "", true},
		{"both in one commit", func(d *drive) {
			d.write("a/p", "old")
			e := d.entry("a/p")
			d.commit(api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev}, put("a/p", "new"), api.Op{Kind: api.OpDelete, Path: "a", Base: e.Rev})
			d.write("a/q", "q")
		}, 2, "", true},
		{"the later one was moved out in the commit that deleted the folder", func(d *drive) {
			reuse(d)
			e := d.entry("a/p")
			d.commit(api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: "kept"}, api.Op{Kind: api.OpDelete, Path: "a", Base: d.seq()})
			d.write("a/q", "q")
		}, 0, "a/\na/p \"old\"\na/q \"q\"\nkept \"new\"\n", true},
		{"a folder that never held it went later", func(d *drive) {
			d.write("a/p", "old")
			d.remove("a/p")
			d.remove("a")
			d.write("a/q", "q")
		}, 0, "a/\na/p \"old\"\na/q \"q\"\n", true},
		{"a folder with a like name went later", func(d *drive) {
			d.write("a/p", "old")
			d.remove("a/p")
			d.write("ab/p", "x")
			d.remove("ab")
		}, 0, "a/\na/p \"old\"\n", false},
	} {
		on(t, c.name, func(t *testing.T, d *drive) {
			c.change(d)
			before := d.tree()
			if _, err := Restore(t.Context(), oldServer{d}, Moment{Path: "a/p"}, Options{DryRun: true}); (err != nil) != c.older {
				t.Errorf("on an older server: %v", err)
			}
			_, err := Restore(t.Context(), d, Moment{Path: "a/p"}, Options{})
			if c.listed == 0 {
				if err != nil {
					t.Fatal(err)
				}
				d.want(c.want)
				return
			}
			if api.CodeOf(err) != api.CodeNotFound || d.tree() != before {
				t.Fatalf("got %v and\n%s", err, d.tree())
			}
			lines := regexp.MustCompile(`(ent_\S+) \(3 bytes, deleted \S+ \S+ by Ada[^;]* in commit \d+( with a)?\)`).FindAllStringSubmatch(err.Error(), -1)
			if len(lines) != c.listed || lines[0][2]+lines[1][2] != " with a" {
				t.Fatalf("the refusal says\n%v", err)
			}
			if lines[0][2] == "" { // two of one commit have no order
				slices.Reverse(lines)
			}
			for i, want := range []string{"new", "old"} {
				to := "copy-of-" + want
				if _, err := Restore(t.Context(), d, Moment{Path: "a/p", ID: lines[i][1], To: to}, Options{}); err != nil {
					t.Fatal(err)
				}
				if got := d.tree(); !strings.Contains(got, to+" \""+want+"\"\n") {
					t.Fatalf("%s is not %s:\n%s", lines[i][1], want, got)
				}
			}
		})
	}

	on(t, "in place, by its id or by its version", func(t *testing.T, d *drive) {
		first := d.write("a/s/p", "old")
		d.remove("a/s/p")
		d.write("a/s/p", "new")
		d.remove("a")
		d.write("a/s/q", "q")
		page, err := d.List(t.Context(), api.ListOptions{Deleted: true, Gone: "a/s/p"})
		if err != nil || len(page.Gone) != 2 || page.Gone[0].With != "a" || page.Gone[1].With != "" || page.Gone[0].Time.IsZero() {
			t.Fatalf("got %+v, %v", page.Gone, err)
		}
		for text, m := range map[string]Moment{"new": {ID: page.Gone[0].Entry.ID}, "old": {Rev: first}} {
			m.Path = "a/s/p"
			result, err := Restore(t.Context(), d, m, Options{})
			if err != nil || len(result.Left) > 0 {
				t.Fatal(result, err)
			}
			d.want("a/\na/s/\na/s/p \"" + text + "\"\na/s/q \"q\"\n")
			d.undo(Selection{Seqs: result.Commits})
		}
		if _, err := Restore(t.Context(), d, Moment{Path: "a/s/p", ID: "ent_nope"}, Options{}); !isGone(err) {
			t.Fatal(err)
		}
	})
	on(t, "the only one, by its version", func(t *testing.T, d *drive) {
		seq := d.write("a/p", "one")
		d.write("a/p", "two")
		d.remove("a")
		if _, err := Restore(t.Context(), d, Moment{Path: "a/p", Rev: seq, To: "p"}, Options{}); err != nil {
			t.Fatal(err)
		}
		d.want("p \"one\"\n")
		if _, err := Restore(t.Context(), d, Moment{Path: "a/p", Rev: 9}, Options{}); !isGone(err) || !strings.Contains(err.Error(), "no version 9") {
			t.Fatal(err)
		}
	})
	on(t, "a folder in a deleted folder", func(t *testing.T, d *drive) {
		d.write("a/s/p", "new")
		d.remove("a")
		page, err := d.List(t.Context(), api.ListOptions{Deleted: true, Gone: "a/s"})
		if err != nil || len(page.Gone) != 1 {
			t.Fatalf("got %+v, %v", page.Gone, err)
		}
		if _, err := Restore(t.Context(), d, Moment{Path: "a/s", ID: page.Gone[0].Entry.ID, To: "s"}, Options{}); err != nil {
			t.Fatal(err)
		}
		d.want("s/\ns/p \"new\"\n")
	})
	on(t, "an earlier file whose name is in use", func(t *testing.T, d *drive) {
		reuse(d)
		page, err := d.List(t.Context(), api.ListOptions{Deleted: true, Gone: "a/p"})
		if err != nil || len(page.Gone) != 1 {
			t.Fatalf("got %+v, %v", page.Gone, err)
		}
		if _, err := Restore(t.Context(), d, Moment{Path: "a/p", ID: page.Gone[0].Entry.ID, To: "back"}, Options{}); err != nil {
			t.Fatal(err)
		}
		d.want("a/\na/p \"new\"\nback \"old\"\n")
	})
}

func (d *drive) seq() int64 {
	d.Helper()
	info, err := d.Info(context.Background())
	if err != nil {
		d.Fatal(err)
	}
	return info.Seq
}
