package cli

import (
	"bytes"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/store"
)

type previewRig struct {
	fileIDRig
	st  *store.Store
	ann *store.Account
	id  string // of the drive
}

// team/cur/x.txt and spare/x.txt share their rev, and keep it when their folders move.
func newPreviewRig(t *testing.T) *previewRig {
	t.Helper()
	st, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	owner, err := st.Setup(t.Context(), "Ann", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	ann, err := st.Account(owner.Secret, "")
	if err != nil {
		t.Fatal(err)
	}
	info, err := ann.CreateDrive(t.Context(), "team")
	if err != nil {
		t.Fatal(err)
	}
	d, err := ann.Open(t.Context(), info.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := &previewRig{fileIDRig: fileIDRig{rig: newRig(t)}, st: st, ann: ann, id: info.ID}
	r.seed = d
	r.ops(previewPut("team/cur/x.txt", fileIDRead), previewPut("spare/x.txt", fileIDOther))
	return r
}

func previewPut(p, text string) api.Op {
	return api.Op{Kind: api.OpPut, Path: p, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}
}

func (r *previewRig) robot(folder string) api.Drive {
	r.t.Helper()
	made, err := r.ann.CreateToken(r.t.Context(), api.TokenRequest{Label: "robot", Kind: api.AgentToken, Grants: []api.Grant{{Drive: r.id, Folder: folder, Write: true}}})
	if err != nil {
		r.t.Fatal(err)
	}
	account, err := r.st.Account(made.Secret, "")
	if err != nil {
		r.t.Fatal(err)
	}
	d, err := account.Open(r.t.Context(), r.id)
	if err != nil {
		r.t.Fatal(err)
	}
	return d
}

func (r *previewRig) askFirst() {
	r.t.Helper()
	now, err := r.seed.Rules(r.t.Context())
	if err == nil {
		_, err = r.seed.SetRules(r.t.Context(), api.Rules{Rev: now.Rev, Rules: []api.Rule{{ID: "ask-first"}}})
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *previewRig) show(id string) (api.HeldDetail, string) {
	r.t.Helper()
	detail, err := r.seed.Held(r.t.Context(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	var out bytes.Buffer
	if err := showHold(r.t.Context(), &out, r.seed, detail, "team", "bonito"); err != nil {
		r.t.Fatal(err)
	}
	return detail, out.String()
}

const (
	previewNothing = "A yes changes nothing now."
	previewMerge   = "Showing the proposed edit against revision"
	previewCopy    = "Make a conflict copy beside team/cur/x.txt"
)

func TestApprovalPreview(t *testing.T) {
	swap := func(r *previewRig) { r.rename("team/cur", "away"); r.rename("spare", "team/cur") }
	edit := func(old, line string) func(*previewRig) {
		return func(r *previewRig) {
			r.write("team/cur/x.txt", strings.Replace(fileIDRead, old+"\n", line+"\n", 1))
		}
	}
	replace := func(r *previewRig) { r.remove("team/cur/x.txt"); r.write("team/cur/x.txt", "new\n") }
	all := []string{"refuse", "merge", "copy"}
	const spare = "spare/x.txt=w,x,y,z, "
	for _, tc := range []struct {
		name   string
		how    []string
		by     string // what the op names the file by
		folder []string
		change func(*previewRig) // while it waits
		shows  []string
		hides  []string
		files  string // after a yes, or "copy" for one conflict copy
	}{
		{"unchanged", all, "both", []string{"", "team"}, func(*previewRig) {},
			[]string{"Change team/cur/x.txt\n", "-d\n+mine\n"}, []string{previewNothing, previewMerge}, spare + "team/cur/x.txt=a,b,c,mine,"},
		{"swapped", all, "both", []string{"", "team"}, swap,
			[]string{previewNothing}, []string{"@@", "Change "}, "away/x.txt=a,b,c,d, team/cur/x.txt=w,x,y,z,"},
		// The same request, and only the server knows that one of them cannot reach the file.
		{"swapped", all, "id", []string{""}, swap,
			[]string{"Change away/x.txt\n", "-d\n+mine\n"}, []string{previewNothing, previewMerge}, "away/x.txt=a,b,c,mine, team/cur/x.txt=w,x,y,z,"},
		{"swapped", all, "id", []string{"team"}, swap,
			[]string{previewNothing}, []string{"@@", "Change "}, "away/x.txt=a,b,c,d, team/cur/x.txt=w,x,y,z,"},
		// Without the ID a yes does replace the other file, so that is what is shown.
		{"swapped", all, "path", []string{"team"}, swap,
			[]string{"Change team/cur/x.txt\n", "-w\n", "+mine\n"}, []string{previewNothing, previewMerge}, "away/x.txt=a,b,c,d, team/cur/x.txt=a,b,c,mine,"},
		{"another line edited", []string{"refuse"}, "both", []string{"team"}, edit("a", "theirs"),
			[]string{previewNothing}, []string{"@@", "Change "}, spare + "team/cur/x.txt=theirs,b,c,d,"},
		{"another line edited", []string{"merge", "copy"}, "both", []string{"", "team"}, edit("a", "theirs"),
			[]string{"Merge the edit into team/cur/x.txt\n", previewMerge, "-d\n+mine\n"}, []string{"theirs", "Change ", previewNothing}, spare + "team/cur/x.txt=theirs,b,c,mine,"},
		{"already merged", []string{"merge", "copy"}, "both", []string{"team"}, func(r *previewRig) { r.write("team/cur/x.txt", "theirs\nb\nc\nmine\n") },
			[]string{keptSame}, []string{previewMerge, "-theirs", "+mine"}, spare + "team/cur/x.txt=theirs,b,c,mine,"},
		{"same line edited", []string{"refuse", "merge"}, "both", []string{"team"}, edit("d", "theirs"),
			[]string{previewNothing}, []string{"@@", "Change "}, spare + "team/cur/x.txt=a,b,c,theirs,"},
		{"same line edited", []string{"copy"}, "both", []string{"team"}, edit("d", "theirs"),
			[]string{previewCopy, "+a\n+b\n+c\n+mine\n"}, []string{"theirs", "Change ", previewNothing}, "copy"},
		{"replaced", []string{"refuse", "merge"}, "both", []string{"team"}, replace,
			[]string{previewNothing}, []string{"@@", "Make "}, spare + "team/cur/x.txt=new,"},
		{"replaced", []string{"copy"}, "both", []string{"team"}, replace,
			[]string{previewCopy, "+a\n+b\n+c\n+mine\n"}, []string{"-new", "Make team/cur/x.txt", "Change team/cur/x.txt", previewNothing}, "copy"},
		{"replaced", []string{"copy"}, "path", []string{"team"}, replace,
			[]string{previewCopy, "+a\n+b\n+c\n+mine\n"}, []string{"-new", "Change ", previewNothing}, "copy"},
		{"deleted", []string{"copy"}, "both", []string{"team"}, func(r *previewRig) { r.remove("team/cur/x.txt") },
			[]string{"Bring back team/cur/x.txt with the proposed content", "+mine\n"}, []string{previewNothing}, spare + "team/cur/x.txt=a,b,c,mine,"},
	} {
		for _, how := range tc.how {
			for _, folder := range tc.folder {
				t.Run(tc.name+"/"+tc.by+"/"+how+"/limited to "+folder, func(t *testing.T) {
					r := newPreviewRig(t)
					r.askFirst()
					robot := r.robot(folder)
					e, err := robot.Stat(t.Context(), "team/cur/x.txt")
					if err != nil {
						t.Fatal(err)
					}
					op := previewPut("team/cur/x.txt", fileIDSave)
					op.Base, op.OnConflict = e.Rev, api.OnConflict(how)
					if tc.by != "path" {
						op.ID = e.ID
					}
					if tc.by == "id" {
						op.Path = ""
					}
					req := api.CommitRequest{Key: "ask", Ops: []api.Op{op}}
					if _, err := robot.Commit(t.Context(), req); api.CodeOf(err) != api.CodeHeld {
						t.Fatalf("not held: %v", err)
					}
					holds, err := r.seed.Holds(t.Context())
					if err != nil || len(holds) != 1 {
						t.Fatal(holds, err)
					}
					id := holds[0].ID
					before, _ := r.show(id)
					tc.change(r)
					was := r.files()

					detail, shown := r.show(id)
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
					if strings.Contains(shown, previewNothing) && before.Mark != detail.Mark {
						// A yes to the earlier preview does not count any more.
						if _, err := r.seed.SettleHold(t.Context(), id, true, before.Mark); api.CodeOf(err) != api.CodeStale || r.files() != was {
							t.Errorf("the earlier yes: %v, files %s", err, r.files())
						}
					}
					if theirs, err := robot.Held(t.Context(), id); err == nil && (theirs.Would != nil || theirs.Mark != "") {
						t.Errorf("robot is told what a yes does: %+v", theirs)
					}

					done, err := r.seed.SettleHold(t.Context(), id, true, detail.Mark)
					if err != nil || done.Applied != detail.Would.Applied || done.Stale != detail.Would.Stale {
						t.Errorf("settled %+v %v, foretold %+v", done, err, *detail.Would)
					}
					result, err := robot.Commit(t.Context(), req)
					t.Logf("robot is told: %+v %v; files %s", result.Results, err, r.files())
					if (err == nil) != (done.Applied == 1) || err != nil && strings.Contains(err.Error(), "away") && folder != "" {
						t.Errorf("robot is told %v", err)
					}
					if got := r.files(); tc.files == "copy" {
						if strings.Count(got, "=") != 3 || !strings.Contains(got, "team/cur/x (conflict") {
							t.Error(got)
						}
					} else if got != tc.files {
						t.Errorf("files are %q, want %q", got, tc.files)
					}
				})
			}
		}
	}
}

// Omit the edit when a yes would only apply the other commit.
func TestApprovalPreviewOfSomeCommits(t *testing.T) {
	r := newPreviewRig(t)
	var add []api.Op
	for i := range 30 {
		add = append(add, previewPut("old/"+strconv.Itoa(i), "x"))
	}
	r.ops(add...)
	robot := r.robot("")
	remove := func(from, to int) []api.Op {
		var ops []api.Op
		for i := from; i < to; i++ {
			e, err := robot.Stat(t.Context(), "old/"+strconv.Itoa(i))
			if err != nil {
				t.Fatal(err)
			}
			ops = append(ops, api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev})
		}
		return ops
	}
	e, err := robot.Stat(t.Context(), "team/cur/x.txt")
	if err != nil {
		t.Fatal(err)
	}
	save := previewPut("team/cur/x.txt", fileIDSave)
	save.ID, save.Base = e.ID, e.Rev
	for i, ops := range [][]api.Op{remove(0, 25), slices.Concat(remove(25, 26), []api.Op{save})} {
		if _, err := robot.Commit(t.Context(), api.CommitRequest{Key: strconv.Itoa(i), Ops: ops}); api.CodeOf(err) != api.CodeHeld {
			t.Fatalf("not held: %v", err)
		}
	}
	holds, err := r.seed.Holds(t.Context())
	if err != nil || len(holds) != 1 {
		t.Fatal(holds, err)
	}
	const sure, some = "It also makes these changes:", "A yes leaves out 1 of its 2 commits"
	if _, shown := r.show(holds[0].ID); !strings.Contains(shown, sure) || strings.Contains(shown, some) {
		t.Error(shown)
	}
	r.write("team/cur/x.txt", "new\n")
	detail, shown := r.show(holds[0].ID)
	t.Logf("would %+v, shown:\n%s", *detail.Would, shown)
	if !strings.Contains(shown, some) || strings.Contains(shown, sure) || strings.Contains(shown, "+mine") {
		t.Error("the refused edit was presented as part of the approval")
	}
	// An older server only counts the refusals.
	before := detail.Commits
	detail.Commits = slices.Clone(before)
	for i := range detail.Commits {
		detail.Commits[i].Outcomes = nil
		detail.Commits[i].Stale = false
	}
	var old bytes.Buffer
	if err := showHold(t.Context(), &old, r.seed, detail, "team", "bonito"); err != nil || !strings.Contains(old.String(), "does not say which commits") || strings.Contains(old.String(), "-new") {
		t.Errorf("older server: %s %v", old.String(), err)
	}
	if done, err := r.seed.SettleHold(t.Context(), holds[0].ID, true, detail.Mark); err != nil || done.Applied != 1 || done.Stale != 1 || r.read("team/cur/x.txt") != "new\n" {
		t.Errorf("%+v %v %s", done, err, r.files())
	}
}

// The command, over a local server: what it asks and says when a yes would do nothing.
func TestApprovalPreviewCommand(t *testing.T) {
	c := newComputer(t)
	c.up(t)
	c.ok(t, "rules", "add", "ask-first")
	person, err := client.New(clientConfig(c.saved(t))).Open(t.Context(), "Drive")
	if err != nil {
		t.Fatal(err)
	}
	made, err := person.Commit(t.Context(), api.CommitRequest{Key: "one", Ops: []api.Op{previewPut("x.txt", fileIDRead)}})
	if err != nil {
		t.Fatal(err)
	}
	secret := strings.TrimSpace(c.ok(t, "token", "create", "--label", "robot").out)
	robot, err := client.New(client.Config{URL: c.saved(t).URL, Token: secret}).Open(t.Context(), "Drive")
	if err != nil {
		t.Fatal(err)
	}
	ask := previewPut("x.txt", fileIDSave)
	ask.ID, ask.Base = made.Results[0].Entry.ID, made.Results[0].Entry.Rev
	if _, err := robot.Commit(t.Context(), api.CommitRequest{Key: "ask", Ops: []api.Op{ask}}); api.CodeOf(err) != api.CodeHeld {
		t.Fatal(err)
	}
	theirs := previewPut("x.txt", "theirs\n")
	theirs.Base = ask.Base
	if _, err := person.Commit(t.Context(), api.CommitRequest{Key: "two", Ops: []api.Op{theirs}}); err != nil {
		t.Fatal(err)
	}
	holds, err := person.Holds(t.Context())
	if err != nil || len(holds) != 1 {
		t.Fatal(holds, err)
	}
	old := isTerminal
	isTerminal = func(io.Reader) bool { return true }
	t.Cleanup(func() { isTerminal = old })
	for _, answer := range []string{"n\n", "y\n"} {
		var out, errOut bytes.Buffer
		status := run(t.Context(), Env{Stdin: strings.NewReader(answer), Stdout: &out, Stderr: &errOut, Getenv: func(k string) string { return c[k] }}, []string{"approve", holds[0].ID})
		t.Logf("%q: %d\n%s%s", answer, status, &errOut, &out)
		if !strings.Contains(errOut.String(), previewNothing) || !strings.Contains(errOut.String(), "Close it without a change? [y/N]") || strings.Contains(errOut.String(), "@@") {
			t.Error("does not say that nothing happens")
		}
		if (status == 0) != (answer == "n\n") {
			t.Errorf("status %d", status)
		}
	}
}
