package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

func TestShowChangesSaysWhenRunPermissionChanges(t *testing.T) {
	file := func(path, cid string, exec bool) api.Entry {
		return api.Entry{Path: path, Kind: api.File, CID: cid, Exec: exec}
	}
	was := func(path, cid string, exec bool) *api.Entry {
		e := file(path, cid, exec)
		return &e
	}
	const (
		gained = "              On accept, it can be run as a program."
		lost   = "              On accept, it can no longer be run as a program."
		only   = " Its content stays the same."
	)
	for _, test := range []struct {
		name   string
		change api.DraftChange
		want   []string
	}{
		{"gained", api.DraftChange{Kind: api.OpPut, Entry: file("a", "1", true), Was: was("a", "1", false)},
			[]string{"    edited    a", gained + only}},
		{"lost", api.DraftChange{Kind: api.OpPut, Entry: file("a", "1", false), Was: was("a", "1", true)},
			[]string{"    edited    a", lost + only}},
		{"content and gained", api.DraftChange{Kind: api.OpPut, Entry: file("a", "2", true), Was: was("a", "1", false)},
			[]string{"    edited    a", gained}},
		{"content and lost", api.DraftChange{Kind: api.OpPut, Entry: file("a", "2", false), Was: was("a", "1", true)},
			[]string{"    edited    a", lost}},
		{"renamed and gained", api.DraftChange{Kind: api.OpMove, Entry: file("b", "1", true), Was: was("a", "1", false)},
			[]string{"    moved     a -> b", gained + only}},
		{"new program", api.DraftChange{Kind: api.OpPut, Entry: file("a", "1", true)},
			[]string{"    new       a", gained}},
		{"content only", api.DraftChange{Kind: api.OpPut, Entry: file("a", "2", true), Was: was("a", "1", true)},
			[]string{"    edited    a"}},
		{"renamed only", api.DraftChange{Kind: api.OpMove, Entry: file("b", "1", true), Was: was("a", "1", true)},
			[]string{"    moved     a -> b"}},
		{"new plain file", api.DraftChange{Kind: api.OpPut, Entry: file("a", "1", false)},
			[]string{"    new       a"}},
		{"deleted program", api.DraftChange{Kind: api.OpDelete, Entry: file("a", "1", true), Was: was("a", "1", true)},
			[]string{"    deleted   a"}},
		{"conflict", api.DraftChange{Kind: api.OpPut, Entry: file("a", "2", true), Was: was("a", "3", false), Conflict: was("a (drive)", "3", false)},
			[]string{"    conflict  a", "              The draft's file can be run as a program. The reviewed drive version cannot.", "              The reviewed drive version is in a (drive)"}},
		{"conflict, drive runs", api.DraftChange{Kind: api.OpPut, Entry: file("a", "2", false), Was: was("a", "3", true), Conflict: was("a (drive)", "3", true)},
			[]string{"    conflict  a", "              The reviewed drive version can be run as a program. The draft's cannot.", "              The reviewed drive version is in a (drive)"}},
		{"edited copy alone gained", api.DraftChange{Kind: api.OpPut, Entry: file("a", "2", false), Was: was("a", "1", false), Conflict: was("copy", "1", true)},
			[]string{"    conflict  a", "              The edited copy is in copy. It can be run as a program."}},
		{"edited copy alone lost", api.DraftChange{Kind: api.OpPut, Entry: file("a", "2", true), Was: was("a", "1", true), Conflict: was("copy", "1", false)},
			[]string{"    conflict  a", "              The edited copy is in copy. It cannot be run as a program."}},
	} {
		var out strings.Builder
		(&fileCall{}).showChanges(&out, []api.DraftChange{test.change}, 1)
		if got, want := out.String(), strings.Join(test.want, "\n")+"\n"; got != want {
			t.Errorf("%s: got\n%swant\n%s", test.name, got, want)
		}
	}
}

func setDraftFile(t *testing.T, d api.Drive, path, text string, run bool) {
	t.Helper()
	e, err := d.Stat(t.Context(), path)
	if err != nil && api.CodeOf(err) != api.CodeNotFound {
		t.Fatal(err)
	}
	_, err = d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpPut, Path: path, Base: e.Rev, Exec: run, Content: &api.Content{Inline: []byte(text), Size: int64(len(text))}},
	}})
	if err != nil {
		t.Fatal(err)
	}
}

func askAboutDraft(d *desk, answer string, paths ...string) result {
	old := isTerminal
	isTerminal = func(io.Reader) bool { return true }
	defer func() { isTerminal = old }()
	return bonito(d.vars, answer+"\n", append([]string{"draft", "accept", "work"}, paths...)...)
}

func TestDraftRunPermissionReview(t *testing.T) {
	d := newDesk(t)
	d.at("team", "both", "old\n")
	d.at("team", "same", "plain\n")
	d.at("team", "old-name", "moved\n")
	setDraftFile(t, d.drive, "loss", "before\n", true)
	d.ok("draft", "new", "work")
	draft, err := d.owner.Open(t.Context(), "team/work")
	if err != nil {
		t.Fatal(err)
	}
	setDraftFile(t, draft, "both", "new\n", true)
	setDraftFile(t, draft, "loss", "after\n", false)
	setDraftFile(t, draft, "same", "plain\n", true)
	d.ok("mv", "--drive", "team/work", "old-name", "new-name")
	setDraftFile(t, draft, "new-name", "moved\n", true)
	setDraftFile(t, draft, "binary", "\x00new", true)

	const gain = "On accept, it can be run as a program."
	const loss = "On accept, it can no longer be run as a program."
	show := d.ok("draft", "show", "work").out
	diff := d.ok("draft", "show", "work", "--diff").out
	for kind, text := range map[string]string{"show": show, "diff": diff} {
		if strings.Count(text, gain) != 4 || strings.Count(text, loss) != 1 || strings.Count(text, "Its content stays the same.") != 2 || strings.Contains(text, "Nothing in it changed.") {
			t.Errorf("%s: misleading permission changes\n%s", kind, text)
		}
	}
	for _, s := range []string{"-old\n+new\n", "-before\n+after\n", "new-name: Moved from old-name. " + gain, "same: " + gain, "binary: New file,"} {
		if !strings.Contains(diff, s) {
			t.Errorf("missing %q in\n%s", s, diff)
		}
	}
	no := askAboutDraft(d, "n", "both")
	if no.status != 0 || !strings.Contains(no.errOut, gain) || strings.Contains(no.errOut, loss) || !strings.Contains(no.errOut, "Nothing was accepted.") {
		t.Errorf("unexpected confirmation: %+v", no)
	}
	d.reads("team", "both", "old\n")
	yes := askAboutDraft(d, "yes", "both", "loss")
	if yes.status != 0 || !strings.Contains(yes.errOut, gain) || !strings.Contains(yes.errOut, loss) || !strings.Contains(yes.out, "Accepted 2 changes") {
		t.Errorf("unexpected acceptance: %+v", yes)
	}
	for name, want := range map[string]bool{"both": true, "loss": false, "same": false} {
		e, err := d.drive.Stat(t.Context(), name)
		if err != nil || e.Exec != want {
			t.Errorf("accepted %s exec=%v, want %v: %v", name, e.Exec, want, err)
		}
	}
	d.reads("team", "both", "new\n")
	d.reads("team", "loss", "after\n")
}

func TestDraftRunPermissionConflict(t *testing.T) {
	d := newDesk(t)
	d.at("team", "file", "original\n")
	d.ok("draft", "new", "work")
	draft, err := d.owner.Open(t.Context(), "team/work")
	if err != nil {
		t.Fatal(err)
	}
	setDraftFile(t, draft, "file", "draft\n", true)
	d.at("team", "file", "drive\n")
	update := d.exits(ExitConflict, "conflict", "draft", "update", "work")
	const direction = "The draft's file can be run as a program. The reviewed drive version cannot."
	if !strings.Contains(update.out, direction) {
		t.Errorf("missing permission difference in %s", update.out)
	}
	review := draftShown(t, d, "work")
	if len(review.Changed) != 1 || review.Changed[0].Conflict == nil {
		t.Fatal("expected one open conflict")
	}
	other := review.Changed[0].Conflict.Path
	for _, tc := range []struct {
		text string
		exec bool
		want string
	}{
		{"drive\n", true, "It can be run as a program."},
		{"edited\n", false, "It cannot be run as a program."},
	} {
		setDraftFile(t, draft, other, tc.text, tc.exec)
		for _, args := range [][]string{{"draft", "show", "work"}, {"draft", "show", "work", "--diff"}} {
			out := d.ok(args...).out
			if !strings.Contains(out, direction) || !strings.Contains(out, "The edited copy is in "+other+". "+tc.want) || strings.Contains(out, "On accept,") {
				t.Errorf("misidentified version in %s", out)
			}
		}
	}
	left := d.exits(ExitConflict, "stay in the draft", "draft", "accept", "work", "--yes")
	if !strings.Contains(left.out, direction) || !strings.Contains(left.out, "The edited copy is in "+other) {
		t.Errorf("misleading remaining conflict: %s", left.out)
	}
	d.reads("team", "file", "drive\n")
}

func TestDraftAcceptCountsOnlyHiddenSelectedRunChanges(t *testing.T) {
	d := newDesk(t)
	d.ok("draft", "new", "work")
	draft, err := d.owner.Open(t.Context(), "team/work")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	var ops []api.Op
	for i := 1; i <= 24; i++ {
		name := fmt.Sprintf("file%02d", i)
		paths = append(paths, name)
		ops = append(ops, api.Op{Kind: api.OpPut, Path: name, Exec: i >= 20 && i <= 22 || i == 24, Content: &api.Content{Size: 1, Inline: []byte("x")}})
	}
	if _, err = draft.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: ops}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		paths   []string
		hidden  int
		warning string
	}{
		{paths[:20], 0, ""},
		{append(paths[:20:20], paths[22]), 1, ""},
		{paths[:21], 1, "Run permission changes for 1 more file."},
		{paths[:23], 3, "Run permission changes for 2 more files."},
	} {
		r := askAboutDraft(d, "n", tc.paths...)
		prompt := r.errOut
		more := fmt.Sprintf("and %d more.", tc.hidden)
		if r.status != 0 || strings.Contains(prompt, "bonito draft show lists all.") != (tc.hidden > 0) || tc.hidden > 0 && !strings.Contains(prompt, more) ||
			strings.Contains(prompt, "Run permission changes") != (tc.warning != "") || !strings.Contains(prompt, tc.warning) ||
			strings.Count(prompt, "On accept,") != 1 || strings.Contains(prompt, "file21") || strings.Contains(prompt, "file24") {
			t.Errorf("wrong preview for %d selected paths:\n%s", len(tc.paths), prompt)
		}
	}
	d.exits(ExitNotFound, "nothing there", "stat", "file20")
}

// Human-readable permission notes must not change the machine-readable review.
func TestDraftRunPermissionJSON(t *testing.T) {
	d := newDesk(t)
	d.at("team", "both", "before\n")
	d.ok("draft", "new", "work")
	draft, err := d.owner.Open(t.Context(), "team/work")
	if err != nil {
		t.Fatal(err)
	}
	setDraftFile(t, draft, "both", "after\n", true)
	setDraftFile(t, draft, "new", "new\n", true)
	review, err := d.owner.(api.Drafts).ReviewDraft(t.Context(), "team/work")
	if err != nil {
		t.Fatal(err)
	}
	expected, err := json.Marshal(struct {
		api.DraftReview
		Round int64 `json:"round"`
	}{review, review.Round})
	if err != nil {
		t.Fatal(err)
	}
	if got := d.ok("draft", "show", "work", "--json"); got.out != string(expected)+"\n" || got.errOut != "" {
		t.Error("draft show JSON differs from the reviewed version")
	}
	changes, err := history.DiffDraft(t.Context(), d.drive, draft, review.Changed)
	if err != nil {
		t.Fatal(err)
	}
	var lines strings.Builder
	encoder := json.NewEncoder(&lines)
	for _, change := range changes {
		if err := encoder.Encode(change); err != nil {
			t.Fatal(err)
		}
	}
	if got := d.ok("draft", "show", "work", "--diff", "--json"); got.out != lines.String() || got.errOut != "" {
		t.Error("draft diff JSON differs from the file diffs")
	}
	accepted := d.ok("draft", "accept", "work", "--yes", "--json")
	var done api.Acceptance
	if err := json.Unmarshal([]byte(accepted.out), &done); err != nil || done.Seq < 1 || done.Accepted != 2 || len(done.Left) != 0 || accepted.errOut != "" {
		t.Error("unexpected draft accept JSON")
	}
}

func TestDraftAcceptSaysHowManyFilesGo(t *testing.T) {
	d := newDesk(t)
	for i := range 4 {
		d.at("team", fmt.Sprintf("old/sub/%d", i), fmt.Sprint(i))
	}
	d.at("team", "old/kept", "kept")
	d.at("team", "single", "s")
	d.ok("draft", "new", "work")
	d.ok("mv", "--drive", "team/work", "old/kept", "kept")
	d.ok("rm", "--drive", "team/work", "-r", "old")
	d.ok("rm", "--drive", "team/work", "single")
	r := askAboutDraft(d, "n")
	for _, want := range []string{"deleted   old/ with 4 files\n", "deleted   single\n", "In all, this deletes 5 files.\n"} {
		if !strings.Contains(r.errOut, want) {
			t.Errorf("no %q in\n%s", want, r.errOut)
		}
	}
}
