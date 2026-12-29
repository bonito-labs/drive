package cli

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/store"
)

// fileIDDrive runs race just before a commit reaches the drive, and keeps the ops sent.
type fileIDDrive struct {
	api.Drive
	race func()
	sent []api.Op
}

func (d *fileIDDrive) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	d.sent = append(d.sent, req.Ops...)
	if d.race != nil {
		d.race()
	}
	return d.Drive.Commit(ctx, req)
}

type fileIDRig struct {
	*rig
	watch *fileIDDrive
}

func eachFileIDRig(t *testing.T, do func(t *testing.T, r fileIDRig)) {
	t.Run("memory", func(t *testing.T) {
		r := newRig(t)
		watch := &fileIDDrive{Drive: r.drive}
		r.drive = watch
		do(t, fileIDRig{r, watch})
	})
	t.Run("store", func(t *testing.T) {
		ctx := t.Context()
		st, err := store.Open(t.TempDir(), store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		owner, err := st.Setup(ctx, "Ann", "laptop")
		if err != nil {
			t.Fatal(err)
		}
		account, err := st.Account(owner.Secret, "")
		if err != nil {
			t.Fatal(err)
		}
		made, err := account.CreateDrive(ctx, "x")
		if err != nil {
			t.Fatal(err)
		}
		d, err := account.Open(ctx, made.ID)
		if err != nil {
			t.Fatal(err)
		}
		r := newRig(t)
		watch := &fileIDDrive{Drive: d}
		r.seed, r.drive = d, watch
		do(t, fileIDRig{r, watch})
	})
}

func (r fileIDRig) ops(ops ...api.Op) {
	r.t.Helper()
	if _, err := r.seed.Commit(r.t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: ops}); err != nil {
		r.t.Fatal(err)
	}
}

// rename moves a file or folder.
func (r fileIDRig) rename(from, to string) {
	r.t.Helper()
	e, err := r.seed.Stat(r.t.Context(), from)
	if err != nil {
		r.t.Fatal(err)
	}
	r.ops(api.Op{Kind: api.OpMove, ID: e.ID, Path: from, Base: e.Rev, To: to})
}

func (r fileIDRig) remove(path string) {
	r.t.Helper()
	e, err := r.seed.Stat(r.t.Context(), path)
	if err != nil {
		r.t.Fatal(err)
	}
	r.ops(api.Op{Kind: api.OpDelete, ID: e.ID, Path: path, Base: e.Rev})
}

// files is every file and its content.
func (r fileIDRig) files() string {
	r.t.Helper()
	page, err := r.seed.List(r.t.Context(), api.ListOptions{Recursive: true})
	if err != nil {
		r.t.Fatal(err)
	}
	var all []string
	for _, e := range page.Entries {
		if e.Kind == api.File {
			all = append(all, e.Path+"="+strings.ReplaceAll(r.read(e.Path), "\n", ","))
		}
	}
	return strings.Join(all, " ")
}

// get reads a file as a script would, and returns the --base and --file-id for its save.
func (r fileIDRig) get(path, local string) []string {
	r.t.Helper()
	status, out, errOut := r.cli("", "get", "--json", path, local)
	var got struct {
		ID  string
		Rev int64
	}
	if status != 0 || json.Unmarshal([]byte(out), &got) != nil || got.ID == "" || got.Rev == 0 {
		r.t.Fatalf("get --json: %d %q %q", status, out, errOut)
	}
	return []string{"--base", strconv.FormatInt(got.Rev, 10), "--file-id", got.ID}
}

const (
	fileIDRead  = "a\nb\nc\nd\n"
	fileIDSave  = "a\nb\nc\nmine\n"
	fileIDOther = "w\nx\ny\nz\n"
)

// Two files of one commit share their rev, and a folder move does not change it.
func (r fileIDRig) twoFolders() {
	put := func(p, text string) api.Op {
		return api.Op{Kind: api.OpPut, Path: p, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}
	}
	r.ops(put("a/x.txt", fileIDRead), put("b/x.txt", fileIDOther))
	r.rename("a", "cur")
}

func (r fileIDRig) swap() {
	r.rename("cur", "old")
	r.rename("b", "cur")
}

func TestPutFileIDReadToSave(t *testing.T) {
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		t.Chdir(t.TempDir())
		r.write("reports/prices.csv", "item,price\npen,2\ncup,5\n")

		guard := r.get("reports/prices.csv", "prices.csv")
		for _, edit := range [][2]string{{"pen,2", "pen,3"}, {"cup,5", "cup,6"}} {
			text, err := os.ReadFile("prices.csv")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile("prices.csv", []byte(strings.Replace(string(text), edit[0], edit[1], 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			args := append([]string{"put", "--json"}, guard...)
			status, out, errOut := r.cli("", append(args, "prices.csv", "reports/prices.csv")...)
			var saved api.OpResult
			if status != 0 || errOut != "" || json.Unmarshal([]byte(out), &saved) != nil || saved.Outcome != api.Applied || saved.Entry.ID != guard[3] {
				t.Fatalf("put: %d %q %q", status, out, errOut)
			}
			guard[1] = strconv.FormatInt(saved.Entry.Rev, 10)
		}
		if got := r.files(); got != "reports/prices.csv=item,price,pen,3,cup,6," {
			t.Error(got)
		}
	})
}

func TestPutFileIDAfterChanges(t *testing.T) {
	const (
		swapped  = "cur/x.txt=w,x,y,z, old/x.txt=a,b,c,d,"
		renamed  = "b/x.txt=w,x,y,z, cur/y.txt=a,b,c,d,"
		replaced = "b/x.txt=w,x,y,z, cur/x.txt=new,"
		refused  = ExitConflict
	)
	for _, tc := range []struct {
		name   string
		race   bool // the change happens after put looked, just before its commit
		change func(r fileIDRig)
		how    string
		status int
		want   string // files afterwards, or "copy" for one conflict copy
	}{
		{"swapped", false, fileIDRig.swap, "refuse", refused, swapped},
		{"swapped", false, fileIDRig.swap, "merge", refused, swapped},
		{"swapped", false, fileIDRig.swap, "copy", refused, swapped},
		{"swapped during the save", true, fileIDRig.swap, "refuse", refused, swapped},
		{"swapped during the save", true, fileIDRig.swap, "merge", refused, swapped},
		{"swapped during the save", true, fileIDRig.swap, "copy", refused, swapped},
		{"renamed", false, renameRead, "refuse", refused, renamed},
		{"renamed", false, renameRead, "merge", refused, renamed},
		{"renamed", false, renameRead, "copy", refused, renamed},
		{"renamed during the save", true, renameRead, "refuse", refused, renamed},
		{"renamed during the save", true, renameRead, "merge", refused, renamed},
		{"renamed during the save", true, renameRead, "copy", refused, renamed},
		{"deleted", false, deleteRead, "refuse", refused, "b/x.txt=w,x,y,z,"},
		{"deleted", false, deleteRead, "merge", 0, "b/x.txt=w,x,y,z, cur/x.txt=a,b,c,mine,"},
		{"deleted", false, deleteRead, "copy", 0, "b/x.txt=w,x,y,z, cur/x.txt=a,b,c,mine,"},
		{"deleted and replaced", false, replaceRead, "refuse", refused, replaced},
		{"deleted and replaced", false, replaceRead, "merge", refused, replaced},
		{"deleted and replaced", false, replaceRead, "copy", refused, replaced},
		{"deleted and replaced during the save", true, replaceRead, "refuse", refused, replaced},
		{"deleted and replaced during the save", true, replaceRead, "merge", refused, replaced},
		{"edited elsewhere", false, editLine("a", "theirs"), "refuse", refused, "b/x.txt=w,x,y,z, cur/x.txt=theirs,b,c,d,"},
		{"edited elsewhere", false, editLine("a", "theirs"), "merge", 0, "b/x.txt=w,x,y,z, cur/x.txt=theirs,b,c,mine,"},
		{"edited elsewhere", false, editLine("a", "theirs"), "copy", 0, "b/x.txt=w,x,y,z, cur/x.txt=theirs,b,c,mine,"},
		{"edited on the same line", false, editLine("d", "theirs"), "merge", refused, "b/x.txt=w,x,y,z, cur/x.txt=a,b,c,theirs,"},
		{"edited on the same line", false, editLine("d", "theirs"), "copy", 0, "copy"},
		{"unchanged", false, func(fileIDRig) {}, "refuse", 0, "b/x.txt=w,x,y,z, cur/x.txt=a,b,c,mine,"},
	} {
		t.Run(strings.ReplaceAll(tc.name, " ", "_")+"/"+tc.how, func(t *testing.T) {
			eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
				t.Chdir(t.TempDir())
				r.twoFolders()
				guard := r.get("cur/x.txt", "x.txt")
				if tc.race {
					r.watch.race = func() { tc.change(r) }
				} else {
					tc.change(r)
				}
				args := append([]string{"put", "--on-conflict", tc.how}, guard...)
				status, out, errOut := r.cli(fileIDSave, append(args, "-", "cur/x.txt")...)
				if status != tc.status || status != 0 && (out != "" || errOut == "") {
					t.Errorf("status %d, stdout %q, stderr %q", status, out, errOut)
				}
				if tc.want == "copy" {
					if got := r.files(); strings.Count(got, "=") != 3 || !strings.Contains(got, "cur/x.txt=a,b,c,theirs,") || !strings.Contains(got, "cur/x (conflict") {
						t.Error(got)
					}
				} else if got := r.files(); got != tc.want {
					t.Errorf("files are %q, want %q", got, tc.want)
				}
				if tc.name == "deleted" && status == 0 {
					e, err := r.seed.Stat(t.Context(), "cur/x.txt")
					if err != nil || e.ID != guard[3] {
						t.Fatalf("expected the original file to return, got %+v, %v", e, err)
					}
				}
				if tc.race && len(r.watch.sent) != 1 {
					t.Fatalf("%d ops sent, want 1", len(r.watch.sent))
				}
				for _, op := range r.watch.sent {
					if op.ID != guard[3] || op.Path != "cur/x.txt" || strconv.FormatInt(op.Base, 10) != guard[1] {
						t.Errorf("sent id %q, path %q, base %d; read %v", op.ID, op.Path, op.Base, guard)
					}
				}
			})
		})
	}
}

func renameRead(r fileIDRig) { r.rename("cur/x.txt", "cur/y.txt") }

func deleteRead(r fileIDRig) { r.remove("cur/x.txt") }

func replaceRead(r fileIDRig) {
	deleteRead(r)
	r.write("cur/x.txt", "new\n")
}

func editLine(old, line string) func(fileIDRig) {
	return func(r fileIDRig) {
		r.write("cur/x.txt", strings.Replace(fileIDRead, old+"\n", line+"\n", 1))
	}
}

func TestPutWithoutFileIDSendsNone(t *testing.T) {
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		r.write("x.txt", fileIDRead)
		if status, _, errOut := r.cli(fileIDSave, "put", "--base", "1", "-", "x.txt"); status != 0 {
			t.Fatal(errOut)
		}
		if len(r.watch.sent) != 1 || r.watch.sent[0].ID != "" || r.watch.sent[0].Base != 1 {
			t.Errorf("sent %+v", r.watch.sent)
		}
	})
}

func TestPutFileIDUnknown(t *testing.T) {
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		r.write("x.txt", fileIDRead)
		for _, how := range []string{"refuse", "merge", "copy"} {
			for path, want := range map[string]int{"x.txt": ExitConflict, "gone.txt": ExitNotFound} {
				if status, out, _ := r.cli(fileIDSave, "put", "--base", "1", "--file-id", "ent_none", "--on-conflict", how, "-", path); status != want || out != "" {
					t.Errorf("%s %s: status %d, stdout %q", how, path, status, out)
				}
			}
		}
		if got := r.files(); got != "x.txt=a,b,c,d," {
			t.Error(got)
		}
	})
}

func TestPutFileIDFlags(t *testing.T) {
	r := newRig(t)
	watch := &watchedUpload{Drive: r.drive}
	r.drive = watch
	localFiles(t, "one.txt", "two.txt", "folder/x.txt")
	id := r.write("one.txt", "here").ID
	for _, tc := range []struct {
		says string
		args []string
	}{
		{"--file-id needs --base", []string{"--file-id", id, "one.txt"}},
		{"--file-id needs --base", []string{"--file-id", id, "--base", "0", "one.txt"}},
		{"--file-id needs --base", []string{"--file-id", id, "--replace", "one.txt"}},
		{"--file-id needs --base", []string{"--file-id", id, "-r", "folder"}},
		{"--file-id is empty", []string{"--file-id", "", "--base", "1", "one.txt"}},
		{"--file-id is empty", []string{"--file-id=", "--replace", "one.txt"}},
		{"use --base or --replace", []string{"--file-id", id, "--base", "1", "--replace", "one.txt"}},
		{"--base is for one file", []string{"--file-id", id, "--base", "1", "one.txt", "two.txt", "docs/"}},
		{"--base is for one file", []string{"--file-id", id, "--base", "1", "-r", "folder"}},
		{"--base cannot be negative", []string{"--file-id", id, "--base", "-1", "one.txt"}},
	} {
		r.expect(ExitUsage, "", tc.says, append([]string{"put"}, tc.args...)...)
	}
	if watch.requests.Load() != 0 || r.read("one.txt") != "here" {
		t.Error("a refused command reached the drive")
	}
}
