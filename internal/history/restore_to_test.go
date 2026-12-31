package history

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/names"
	"github.com/bonito-labs/drive/internal/store"
)

// lookups counts what is asked of a drive, and can fail a commit.
type lookups struct {
	api.Drive
	n      atomic.Int64
	commit func(n int64) error
	made   int64
}

func (d *lookups) Info(ctx context.Context) (api.DriveInfo, error) {
	d.n.Add(1)
	return d.Drive.Info(ctx)
}

func (d *lookups) Stat(ctx context.Context, p string) (api.Entry, error) {
	d.n.Add(1)
	return d.Drive.Stat(ctx, p)
}

func (d *lookups) StatID(ctx context.Context, id string) (api.Entry, error) {
	d.n.Add(1)
	return d.Drive.StatID(ctx, id)
}

func (d *lookups) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	d.n.Add(1)
	return d.Drive.List(ctx, opt)
}

func (d *lookups) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	d.n.Add(1)
	return d.Drive.Manifest(ctx, id, rev)
}

func (d *lookups) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	d.n.Add(1)
	return d.Drive.History(ctx, opt)
}

func (d *lookups) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	d.made++
	if d.commit != nil {
		if err := d.commit(d.made); err != nil {
			return api.CommitResult{}, err
		}
	}
	return d.Drive.Commit(ctx, req)
}

// writeMany saves n small files in folders of ten.
func (d *drive) writeMany(folder string, n int) (seq int64) {
	d.Helper()
	for start := 0; start < n; start += api.MaxOps {
		var ops []api.Op
		for i := start; i < min(n, start+api.MaxOps); i++ {
			text := fmt.Sprint("file ", i)
			ops = append(ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("%s/%03d/%d", folder, i/10, i), Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}})
		}
		seq = d.commit(ops...)
	}
	return seq
}

func TestRestoreCopyAsksLittle(t *testing.T) {
	on(t, "many files", func(t *testing.T, d *drive) {
		seq := d.writeMany("docs", 200)
		asked := &lookups{Drive: d}
		got, err := Restore(t.Context(), asked, Moment{Path: "docs", AsOf: seq, To: "copy"}, Options{DryRun: true})
		if err != nil || len(got.Done) != 200 || len(got.Left) != 0 {
			t.Fatalf("done %d, left %d, %v", len(got.Done), len(got.Left), err)
		}
		if n := asked.n.Load(); n > 10 {
			t.Errorf("a copy of 200 files asked the server %d times", n)
		}
	})
}

func TestRestoreCopyKeepsContent(t *testing.T) {
	on(t, "empty, runnable and large files", func(t *testing.T, d *drive) {
		large := bytes.Repeat([]byte("0123456789abcdef"), api.BlockSize/16+1)
		contents := map[string][]byte{"empty": {}, "run": []byte("#!/bin/sh\n"), "one block": large[:api.BlockSize], "two blocks": large}
		for name, data := range contents {
			body, err := api.Upload(t.Context(), d, bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			d.commit(api.Op{Kind: api.OpPut, Path: "docs/" + name, Exec: name == "run", Content: body})
		}
		seq := d.seq()
		d.remove("docs")
		if _, err := Restore(t.Context(), d, Moment{Path: "docs", AsOf: seq, To: "copy"}, Options{}); err != nil {
			t.Fatal(err)
		}
		for name, want := range contents {
			e := d.entry("copy/" + name)
			got, err := apitest.ReadAll(t.Context(), d, e.ID, e.Rev)
			if err != nil || !bytes.Equal(got, want) || e.Exec != (name == "run") {
				t.Errorf("%s has %d bytes, exec %v, %v", name, len(got), e.Exec, err)
			}
		}
	})
}

func TestRestoreCopyBesideWhatIsThere(t *testing.T) {
	on(t, "a folder, a file and other cases of a name", func(t *testing.T, d *drive) {
		for _, p := range []string{"docs/a", "docs/b", "docs/c/x", "docs/c/y", "docs/d/x", "docs/d/y", "docs/e"} {
			d.write(p, p)
		}
		seq := d.seq()
		d.write("copy/a", "docs/a")
		d.write("copy/B", "docs/b")
		d.write("copy/c", "a file")
		d.write("copy/D/x", "docs/d/x")
		d.write("copy/e/f", "a folder")
		got, err := Restore(t.Context(), d, Moment{Path: "docs", AsOf: seq, To: "copy"}, Options{})
		if err != nil || len(got.Done)+len(got.Commits) != 0 {
			t.Fatalf("%+v, %v", got, err)
		}
		var left []string
		for _, s := range got.Left {
			left = append(left, s.Path+": "+strings.TrimSuffix(s.Text, " Choose another place."))
		}
		if got, want := strings.Join(left, "\n"), "copy/b: copy/B is already there.\ncopy/c/x: copy/c is already there.\ncopy/c/y: copy/c is already there.\n"+
			"copy/d/x: copy/D is already there.\ncopy/d/y: copy/D is already there.\ncopy/e: Something else is there."; got != want {
			t.Errorf("got\n%s\nwant\n%s", got, want)
		}
	})
}

func TestRestoreCopyWithAccessToAFolder(t *testing.T) {
	mem := apitest.NewMem("test")
	open := func(a api.Actor) api.Drive { return mem.Open(apitest.Grant{Actor: a}) }
	d := &drive{t, open, open(ada)}
	d.write("team/x/src/a", "a")
	d.write("team/x/src/x/f", "old")
	seq := d.write("team/x/f", "taken")
	one := mem.Open(apitest.Grant{Actor: bob, Prefix: "team/x"})

	// The folder above is hidden, and what is in the visible one still counts.
	got, err := Restore(t.Context(), one, Moment{Path: "team/x/src", AsOf: seq, To: "team"}, Options{DryRun: true})
	if err != nil || steps(got.Left) != "left team/x/f" {
		t.Errorf("done %s, left %s, %v", steps(got.Done), steps(got.Left), err)
	}
	// The listing of that time names a file that has left the folder since.
	d.move("team/x/src/a", "team/a")
	for _, dry := range []bool{true, false} {
		if _, err := Restore(t.Context(), one, Moment{Path: "team/x/src", AsOf: seq, To: "team/x/copy"}, Options{DryRun: dry}); !isGone(err) {
			t.Errorf("dry %v: copied a file that it cannot read: %v", dry, err)
		}
	}
}

func TestRestoreCopyRefusesALongPath(t *testing.T) {
	d := newDrive(t)
	d.write("docs/a", "a")
	seq := d.write("docs/b"+strings.Repeat("b", 100), "b")
	to := strings.TrimSuffix(strings.Repeat(strings.Repeat("t", 99)+"/", (names.MaxPath-50)/100), "/")
	to += "/" + strings.Repeat("t", names.MaxPath-50-len(to))
	if _, err := Restore(t.Context(), d, Moment{Path: "docs", AsOf: seq, To: to}, Options{DryRun: true}); api.CodeOf(err) != api.CodeBadName {
		t.Errorf("got %v", err)
	}
}

// The first commit of a large copy may be all that got through.
func TestRestoreCopyAgainAfterALostConnection(t *testing.T) {
	d := newDrive(t)
	n := api.MaxOps + 150
	seq := d.writeMany("docs", n)
	lost := errors.New("connection lost")
	cut := &lookups{Drive: d, commit: func(n int64) error {
		if n > 1 {
			return lost
		}
		return nil
	}}
	m := Moment{Path: "docs", AsOf: seq, To: "copy"}
	got, err := Restore(t.Context(), cut, m, Options{})
	if !errors.Is(err, lost) || len(got.Commits) != 1 || len(got.Done) != api.MaxOps {
		t.Fatalf("%d commits, %d done, %v", len(got.Commits), len(got.Done), err)
	}
	if got, err = Restore(t.Context(), d, m, Options{}); err != nil || len(got.Done) != n-api.MaxOps || len(got.Left) != 0 {
		t.Fatalf("%d done, %d left, %v", len(got.Done), len(got.Left), err)
	}
	files := map[string]string{}
	entries, err := all(t.Context(), d, api.ListOptions{Recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		files[e.Path] = e.CID
	}
	for p, cid := range files {
		if rest, ok := strings.CutPrefix(p, "docs"); ok && files["copy"+rest] != cid {
			t.Fatalf("%s was not copied", p)
		}
	}
}

// A server that came back from a damaged backup knows a file and lost its bytes.
func TestRestoreCopyOfLostContent(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	s, err := store.Open(t.TempDir(), store.Options{})
	must(err)
	first, err := s.Setup(ctx, ada.Name, "laptop")
	must(err)
	account, err := s.Account(first.Secret, "")
	must(err)
	made, err := account.CreateDrive(ctx, "work")
	must(err)
	d, err := account.Open(ctx, made.ID)
	must(err)
	body, err := api.Upload(ctx, d, bytes.NewReader(bytes.Repeat([]byte("x"), api.MaxInline+1)))
	must(err)
	saved, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "docs/plan", Content: body}}})
	must(err)
	backup, to := t.TempDir(), t.TempDir()
	_, err = s.Backup(ctx, backup, false)
	must(err)
	must(s.Close())
	must(filepath.WalkDir(backup, func(p string, _ os.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(filepath.Base(p), body.Blocks[0]) {
			return os.Remove(p)
		}
		return err
	}))
	if lost, err := store.Restore(ctx, backup, to, store.RestoreOptions{Damaged: true}); err != nil || lost != 1 {
		t.Fatal(lost, err)
	}
	s, err = store.Open(to, store.Options{})
	must(err)
	defer s.Close()
	account, err = s.Account(first.Secret, "")
	must(err)
	d, err = account.Open(ctx, made.ID)
	must(err)
	got, err := Restore(ctx, d, Moment{Path: "docs", AsOf: saved.Seq, To: "copy"}, Options{})
	if api.CodeOf(err) != api.CodeMissing || len(got.Commits) != 0 {
		t.Errorf("%+v, %v", got, err)
	}
	if _, err := d.Stat(ctx, "copy"); !isGone(err) {
		t.Errorf("made an empty copy: %v", err)
	}
}
