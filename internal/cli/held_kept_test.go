package cli

import (
	"bytes"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

const (
	keptFile = "Keep team/cur/x.txt\nIt changed or was replaced, so a yes leaves it alone.\n"
	keptSame = "Leave team/cur/x.txt unchanged. The drive already has this edit.\n"
)

// What the preview says of each file against what the store then does.
func TestApprovalPreviewKept(t *testing.T) {
	change := func(r *previewRig) { r.write("team/cur/x.txt", "new\n") }
	replace := func(r *previewRig) { r.remove("team/cur/x.txt"); r.write("team/cur/x.txt", "new\n") }
	type entry func(path string) api.Entry
	note := previewPut("note.txt", "hi\n")
	drop := func(e api.Entry) api.Op { return api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev} }
	// For a folder the base is what the agent had seen of the drive.
	dropTeam := func(at entry) api.Op {
		return api.Op{Kind: api.OpDelete, ID: at("team").ID, Base: max(at("team/cur/x.txt").Rev, at("team/b.txt").Rev, at("team/c.txt").Rev)}
	}
	save := func(e api.Entry, how api.OnConflict) api.Op {
		op := previewPut(e.Path, fileIDSave)
		op.ID, op.Base, op.OnConflict = e.ID, e.Rev, how
		return op
	}
	const rest = "note.txt=hi, spare/x.txt=w,x,y,z, team/b.txt=b, team/c.txt=c,"
	for _, tc := range []struct {
		name   string
		ops    func(at entry) []api.Op
		change func(*previewRig) // while it waits
		shows  []string
		hides  []string
		would  api.HoldResult
		files  string // after a yes
	}{
		{"deleted as asked", func(at entry) []api.Op { return []api.Op{note, drop(at("team/cur/x.txt"))} }, func(*previewRig) {},
			[]string{"Make note.txt\n", "\nDelete team/cur/x.txt\n\nIn all, a yes deletes 1 file:\n"}, []string{"Keep ", "Not deleted", "already"},
			api.HoldResult{Applied: 1, Files: 1}, rest},
		{"another file changed", func(at entry) []api.Op { return []api.Op{note, drop(at("team/cur/x.txt"))} }, func(r *previewRig) { r.write("team/b.txt", "new\n") },
			[]string{"Make note.txt\n", "\nDelete team/cur/x.txt\n\nIn all, a yes deletes 1 file:\n"}, []string{"Keep ", "Not deleted", "already"},
			api.HoldResult{Applied: 1, Files: 1}, strings.Replace(rest, "=b,", "=new,", 1)},
		{"changed", func(at entry) []api.Op { return []api.Op{note, drop(at("team/cur/x.txt"))} }, change,
			[]string{"Make note.txt\n", keptFile, "Not deleted, as they changed or came there since: 1 file\n"}, []string{"Delete ", "a yes deletes"},
			api.HoldResult{Applied: 1, Kept: 1}, rest + " team/cur/x.txt=new,"},
		{"replaced, by path", func(at entry) []api.Op {
			return []api.Op{note, {Kind: api.OpDelete, Path: "team/cur/x.txt", Base: at("team/cur/x.txt").Rev}}
		}, replace,
			[]string{"Make note.txt\n", keptFile}, []string{"Delete ", "a yes deletes"},
			api.HoldResult{Applied: 1, Kept: 1}, rest + " team/cur/x.txt=new,"},
		{"replaced, by ID", func(at entry) []api.Op { return []api.Op{note, drop(at("team/cur/x.txt"))} }, replace,
			[]string{"Make note.txt\n", "team/cur/x.txt was already deleted.\n"}, []string{"Keep ", "a yes deletes", "Not deleted"},
			api.HoldResult{Applied: 1}, rest + " team/cur/x.txt=new,"},
		{"one of two changed", func(at entry) []api.Op { return []api.Op{drop(at("team/cur/x.txt")), drop(at("team/b.txt"))} }, change,
			[]string{keptFile, "\nDelete team/b.txt\n", "In all, a yes deletes 1 file:\n  team/b.txt\nNot deleted, as they changed or came there since: 1 file\n"}, []string{"Delete team/cur", "Keep team/b"},
			api.HoldResult{Applied: 1, Files: 1, Kept: 1}, "spare/x.txt=w,x,y,z, team/c.txt=c, team/cur/x.txt=new,"},
		{"moved first", func(at entry) []api.Op {
			return []api.Op{{Kind: api.OpMove, ID: at("spare").ID, Base: at("spare").Rev, To: "away"}, drop(at("spare/x.txt")), drop(at("team/cur/x.txt"))}
		}, change,
			[]string{keptFile, "\nDelete away/x.txt\n"}, []string{"Keep away", "Delete team"},
			api.HoldResult{Applied: 1, Files: 1, Kept: 1}, "team/b.txt=b, team/c.txt=c, team/cur/x.txt=new,"},
		{"only a delete, changed", func(at entry) []api.Op { return []api.Op{drop(at("team/cur/x.txt"))} }, change,
			[]string{previewNothing}, []string{"Delete ", "Keep "},
			api.HoldResult{Stale: 1, Kept: 1}, strings.TrimPrefix(rest, "note.txt=hi, ") + " team/cur/x.txt=new,"},

		{"folder", func(at entry) []api.Op { return []api.Op{note, dropTeam(at)} }, func(*previewRig) {},
			[]string{"\nDelete the folder team with 3 files\n"}, []string{"Keep ", "stays", "Not deleted"},
			api.HoldResult{Applied: 1, Files: 3}, "note.txt=hi, spare/x.txt=w,x,y,z,"},
		{"folder, one changed and one new", func(at entry) []api.Op { return []api.Op{note, dropTeam(at)} }, func(r *previewRig) { change(r); r.write("team/n.txt", "n\n") },
			[]string{"\nKeep the folder team\nDelete 2 files inside it.\n", "Not deleted, as they changed or came there since: 2 files"}, []string{"Delete the folder"},
			api.HoldResult{Applied: 1, Files: 2, Kept: 2}, "note.txt=hi, spare/x.txt=w,x,y,z, team/cur/x.txt=new, team/n.txt=n,"},
		{"folder, new empty child", func(at entry) []api.Op { return []api.Op{note, dropTeam(at)} }, func(r *previewRig) { r.ops(api.Op{Kind: api.OpMkdir, Path: "team/empty"}) },
			[]string{"\nKeep the folder team\nDelete 3 files inside it.\n"}, []string{"Delete the folder", "Not deleted"},
			api.HoldResult{Applied: 1, Files: 3}, "note.txt=hi, spare/x.txt=w,x,y,z,"},
		{"folder, renamed", func(at entry) []api.Op { return []api.Op{note, dropTeam(at)} }, func(r *previewRig) { r.rename("team", "group") },
			[]string{"\nKeep the folder group\n", "Not deleted, as they changed or came there since: 3 files"}, []string{"Delete "},
			api.HoldResult{Applied: 1, Kept: 3}, "group/b.txt=b, group/c.txt=c, group/cur/x.txt=a,b,c,d, note.txt=hi, spare/x.txt=w,x,y,z,"},

		{"same save, refuse", func(at entry) []api.Op { return []api.Op{note, save(at("team/cur/x.txt"), api.Refuse)} }, func(r *previewRig) { r.write("team/cur/x.txt", fileIDSave) },
			[]string{keptSame}, []string{previewMerge, "merges", "+mine"},
			api.HoldResult{Applied: 1}, rest + " team/cur/x.txt=a,b,c,mine,"},
		{"same save, merge", func(at entry) []api.Op { return []api.Op{note, save(at("team/cur/x.txt"), api.Merge)} }, func(r *previewRig) { r.write("team/cur/x.txt", fileIDSave) },
			[]string{keptSame}, []string{previewMerge, "merges", "+mine"},
			api.HoldResult{Applied: 1}, rest + " team/cur/x.txt=a,b,c,mine,"},
		{"same save, copy, and a delete", func(at entry) []api.Op {
			return []api.Op{note, save(at("team/cur/x.txt"), api.Copy), drop(at("team/b.txt"))}
		}, func(r *previewRig) { r.write("team/cur/x.txt", fileIDSave); r.write("team/b.txt", "new\n") },
			[]string{keptSame, "\nKeep team/b.txt\n"}, []string{previewMerge, "new file", "+mine", "Delete "},
			api.HoldResult{Applied: 1, Kept: 1}, "note.txt=hi, spare/x.txt=w,x,y,z, team/b.txt=new, team/c.txt=c, team/cur/x.txt=a,b,c,mine,"},
		{"same save, but a program", func(at entry) []api.Op {
			op := save(at("team/cur/x.txt"), api.Merge)
			op.Exec = true
			return []api.Op{note, op}
		}, func(r *previewRig) { r.write("team/cur/x.txt", fileIDSave) },
			[]string{"Merge the edit into team/cur/x.txt\n", previewMerge, "It can be run as a program."}, []string{keptSame},
			api.HoldResult{Applied: 1}, rest + " team/cur/x.txt=a,b,c,mine,"},
		{"same save after a delete", func(at entry) []api.Op {
			return []api.Op{drop(at("team/cur/x.txt")), previewPut("team/cur/x.txt", fileIDRead)}
		}, func(*previewRig) {},
			[]string{"\nDelete team/cur/x.txt\n"}, []string{keptSame, "Keep "},
			api.HoldResult{Applied: 1, Files: 1}, strings.TrimPrefix(rest, "note.txt=hi, ") + " team/cur/x.txt=a,b,c,d,"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPreviewRig(t)
			r.ops(previewPut("team/b.txt", "b\n"), previewPut("team/c.txt", "c\n"))
			r.askFirst()
			robot := r.robot("")
			req := api.CommitRequest{Key: "ask", Ops: tc.ops(func(path string) api.Entry {
				e, err := robot.Stat(t.Context(), path)
				if err != nil {
					t.Fatal(err)
				}
				return e
			})}
			if _, err := robot.Commit(t.Context(), req); api.CodeOf(err) != api.CodeHeld {
				t.Fatalf("not held: %v", err)
			}
			holds, err := r.seed.Holds(t.Context())
			if err != nil || len(holds) != 1 {
				t.Fatal(holds, err)
			}
			tc.change(r)

			detail, shown := r.show(holds[0].ID)
			t.Logf("would %+v, shown:\n%s", *detail.Would, shown)
			for _, want := range tc.shows {
				if !strings.Contains(shown, want) {
					t.Errorf("does not say %q", want)
				}
			}
			for _, bad := range tc.hides {
				if strings.Contains(shown, bad) {
					t.Errorf("says %q", bad)
				}
			}
			done, err := r.seed.SettleHold(t.Context(), holds[0].ID, true, detail.Mark)
			if err != nil || done != tc.would || *detail.Would != tc.would {
				t.Errorf("settled %+v %v, foretold %+v, want %+v", done, err, *detail.Would, tc.would)
			}
			if got := r.files(); got != tc.files {
				t.Errorf("files are %q, want %q", got, tc.files)
			}
		})
	}
}

// A large delete that a yes no longer does, in one commit with an edit that it still does.
func TestApprovalPreviewKeptCommand(t *testing.T) {
	c := newComputer(t)
	c.up(t)
	person, err := client.New(clientConfig(c.saved(t))).Open(t.Context(), "Drive")
	if err != nil {
		t.Fatal(err)
	}
	var add []api.Op
	for i := range 25 {
		add = append(add, previewPut("old/"+strconv.Itoa(i), "x"))
	}
	made, err := person.Commit(t.Context(), api.CommitRequest{Key: "one", Ops: add})
	if err != nil {
		t.Fatal(err)
	}
	secret := strings.TrimSpace(c.ok(t, "token", "create", "--label", "robot").out)
	robot, err := client.New(client.Config{URL: c.saved(t).URL, Token: secret}).Open(t.Context(), "Drive")
	if err != nil {
		t.Fatal(err)
	}
	ask := []api.Op{previewPut("note.txt", "hi\n")}
	for i, done := range made.Results {
		ask = append(ask, api.Op{Kind: api.OpDelete, ID: done.Entry.ID, Base: done.Entry.Rev})
		add[i].Base, add[i].Content = done.Entry.Rev, &api.Content{Size: 3, Inline: []byte("new")}
	}
	if _, err := robot.Commit(t.Context(), api.CommitRequest{Key: "ask", Ops: ask}); api.CodeOf(err) != api.CodeHeld {
		t.Fatal(err)
	}
	if _, err := person.Commit(t.Context(), api.CommitRequest{Key: "two", Ops: add}); err != nil {
		t.Fatal(err)
	}
	holds, err := person.Holds(t.Context())
	if err != nil || len(holds) != 1 {
		t.Fatal(holds, err)
	}
	old := isTerminal
	isTerminal = func(io.Reader) bool { return true }
	t.Cleanup(func() { isTerminal = old })
	var out, errOut bytes.Buffer
	status := run(t.Context(), Env{Stdin: strings.NewReader("y\n"), Stdout: &out, Stderr: &errOut, Getenv: func(k string) string { return c[k] }}, []string{"approve", holds[0].ID})
	t.Logf("%d\n%s%s", status, &errOut, &out)
	for _, want := range []string{"Not deleted, as they changed or came there since: 25 files\n", "Make note.txt\n", "Let it go ahead? [y/N]"} {
		if !strings.Contains(errOut.String(), want) {
			t.Errorf("does not say %q", want)
		}
	}
	if strings.Contains(errOut.String(), "Delete them?") || status != 0 {
		t.Errorf("status %d, or it asks to delete files that stay", status)
	}
	page, err := person.List(t.Context(), api.ListOptions{Recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	files := 0
	for _, e := range page.Entries {
		if e.Kind == api.File {
			files++
		}
	}
	if files != 26 {
		t.Errorf("%d files are left", files)
	}
}
