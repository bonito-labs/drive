package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func checkExportTree(t *testing.T, dir string, want map[string]string) {
	t.Helper()
	tree := map[string]string{}
	err := fs.WalkDir(os.DirFS(dir), ".", func(p string, e fs.DirEntry, err error) error {
		if err != nil || p == "." || p == exportMark {
			return err
		}
		switch {
		case e.IsDir():
			tree[p+"/"] = ""
		case e.Type()&fs.ModeSymlink != 0:
			tree[p], err = os.Readlink(filepath.Join(dir, p))
		default:
			var data []byte
			data, err = os.ReadFile(filepath.Join(dir, p))
			tree[p] = string(data)
		}
		return err
	})
	if err != nil || !maps.Equal(tree, want) {
		t.Fatalf("tree %v, want %v: %v", tree, want, err)
	}
}

func TestExportResumePinnedCommit(t *testing.T) {
	r := fileIDRig{rig: newRig(t)}
	e := r.write("docs/file", "original")
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d := r.drive
	r.drive = duringBlock{d, e.CID, func() error {
		cancel()
		return context.Canceled
	}}
	var msg strings.Builder
	env := Env{Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: &msg, Getenv: func(string) string { return "" }}
	n := run(ctx, env, []string{"export", "--at", "0s", dir})
	if n != ExitFailed || !strings.Contains(msg.String(), "commit 1") || !strings.Contains(msg.String(), "--resume") {
		t.Fatalf("stop: %d %s", n, msg.String())
	}
	checkExportTree(t, dir, map[string]string{"docs/": ""})
	r.drive = d
	r.rename("docs/file", "other")
	r.write("docs/file", "replacement")
	r.expect(ExitFailed, "", "commit 1", "export", "--resume", "--at", "3", dir)
	for i := range 2 {
		n, out, msg := r.cli("", "export", "--resume", "--json", dir)
		var s exportSummary
		if n != 0 || json.Unmarshal([]byte(out), &s) != nil || s.Seq != 1 || s.Written != 1-i || s.Reused != i {
			t.Fatalf("retry %d: %d %s %s", i, n, out, msg)
		}
		checkExportTree(t, dir, map[string]string{"docs/": "", "docs/file": "original"})
	}
}

func TestExportResumeOccupied(t *testing.T) {
	d := newDesk(t)
	d.at("team", "docs/a", "saved")
	d.at("team", "docs/b", "expected")
	d.at("team", "docs/nested/c", "missing")
	d.ok("mv", "docs/nested/c", "elsewhere")
	// b has the right size, a has the right content but a different mode and time.
	want := map[string]string{"a": "saved", "b": "personal", "notes": "mine", exportTemp + api.NewKey(): "keep"}
	dir := folder(t, want)
	a := filepath.Join(dir, "a")
	if err := os.Chmod(a, 0o700); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(a)
	if err != nil {
		t.Fatal(err)
	}
	d.exits(ExitFailed, "other files", "export", "--at", "3", "--drive", "team", dir, "docs")
	d.exits(ExitUsage, "commit number", "export", "--resume", "--drive", "team", dir, "docs")
	checkExportTree(t, dir, want)
	got := d.exits(ExitFailed, "changed_here_and_kept", "export", "--json", "--resume", "--at", "3", "--drive", "team", dir, "docs")
	var s exportSummary
	if json.Unmarshal([]byte(got.out), &s) != nil || s.Seq != 3 || s.Written != 1 || s.Reused != 1 || s.Files != 2 || s.Bytes != 12 || len(s.Failed) != 0 || !slices.Equal(s.Kept, []string{"b"}) {
		t.Fatalf("partial: %+v", got)
	}
	want["nested/"], want["nested/c"] = "", "missing"
	checkExportTree(t, dir, want)
	d.exits(ExitFailed, "pinned", "export", "--drive", "team", dir, "docs")
	d.exits(ExitFailed, "commit 3", "export", "--resume", "--at", "4", "--drive", "team", dir, "docs")
	d.exits(ExitFailed, "Changed here", "export", "--resume", "--drive", "team", dir, "docs")
	checkExportTree(t, dir, want)
	if err := os.Rename(filepath.Join(dir, "b"), filepath.Join(dir, "b.mine")); err != nil {
		t.Fatal(err)
	}
	d.ok("export", "--resume", "--drive", "team", dir, "docs")
	want["b.mine"], want["b"] = "personal", "expected"
	checkExportTree(t, dir, want)
	if after, err := os.Stat(a); err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() || !before.ModTime().Equal(after.ModTime()) {
		t.Errorf("changed matching file: %v, %v", after, err)
	}
}

func TestExportResumeLinks(t *testing.T) {
	d := newDesk(t)
	d.at("team", "docs/sub/c", "missing")
	d.at("team", "docs/a", "saved")
	outside := folder(t, map[string]string{"mine": "saved"})
	dir := t.TempDir()
	link := filepath.Join(dir, "sub")
	if err := os.Symlink(outside, link); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink(filepath.Join(outside, "mine"), filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	for _, dst := range []string{link, filepath.Join(link, "child")} {
		d.exits(ExitFailed, "link", "export", "--at", "2", "--drive", "team", dst, "docs")
		d.exits(ExitFailed, "link", "export", "--resume", "--at", "2", "--drive", "team", dst, "docs")
	}
	mark := filepath.Join(dir, exportMark)
	if err := os.Symlink(filepath.Join(outside, "mine"), mark); err != nil {
		t.Fatal(err)
	}
	d.exits(ExitFailed, "regular export record", "export", "--resume", "--at", "2", "--drive", "team", dir, "docs")
	if err := os.Remove(mark); err != nil {
		t.Fatal(err)
	}
	got := d.exits(ExitFailed, "failed", "export", "--json", "--resume", "--at", "2", "--drive", "team", dir, "docs")
	var s exportSummary
	if json.Unmarshal([]byte(got.out), &s) != nil || s.Written != 0 || s.Files != 0 || len(s.Failed) != 3 {
		t.Fatalf("links: %+v", got)
	}
	checkExportTree(t, dir, map[string]string{"a": filepath.Join(outside, "mine"), "sub": outside})
	checkExportTree(t, outside, map[string]string{"mine": "saved"})
	if _, err := os.Lstat(filepath.Join(outside, exportMark)); !os.IsNotExist(err) {
		t.Fatalf("wrote outside: %v", err)
	}
}

func TestExportResumeSavedWhileDownloading(t *testing.T) {
	r := newRig(t)
	e := r.write("nested/file", "drive")
	dir := t.TempDir()
	r.drive = duringBlock{r.drive, e.CID, func() error {
		return os.WriteFile(filepath.Join(dir, "nested", "file"), []byte("local"), 0o644)
	}}
	status, out, msg := r.cli("", "export", "--resume", "--at", "1", dir)
	if status != ExitFailed || !strings.Contains(out, "Changed here") || !strings.Contains(out, "nested/file") {
		t.Fatalf("%d %s %s", status, out, msg)
	}
	checkExportTree(t, dir, map[string]string{"nested/": "", "nested/file": "local"})
}

func TestExportResumeDirectoryReplacedDuringDownload(t *testing.T) {
	r := newRig(t)
	e := r.write("nested/file", "drive")
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "other"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other", filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	var moveErr error
	r.drive = duringBlock{r.drive, e.CID, func() error {
		moveErr = os.Rename(filepath.Join(dir, "nested"), filepath.Join(dir, "old"))
		if moveErr != nil {
			return moveErr
		}
		return os.Rename(filepath.Join(dir, "link"), filepath.Join(dir, "nested"))
	}}
	status, out, msg := r.cli("", "export", "--resume", "--at", "1", dir)
	if runtime.GOOS == "windows" && moveErr != nil {
		t.Skipf("Windows held the open folder in place: %v", moveErr)
	}
	if status != ExitFailed || !strings.Contains(out, "nested/file") {
		t.Errorf("%d %s %s", status, out, msg)
	}
	checkExportTree(t, dir, map[string]string{"other/": "", "old/": "", "nested": "other"})
}

type resumeList struct {
	api.Drive
	change func(*api.EntryPage)
}

func (d resumeList) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	p, err := d.Drive.List(ctx, opt)
	if err == nil {
		d.change(&p)
	}
	return p, err
}

func TestExportResumeSnapshotChanged(t *testing.T) {
	r := newRig(t)
	r.write("file", "drive")
	d := r.drive
	for _, change := range []func(*api.EntryPage){
		func(p *api.EntryPage) { p.Snapshot.Epoch = "restored" },
		func(p *api.EntryPage) { p.Snapshot.Seq = 0 },
	} {
		dir := t.TempDir()
		r.drive = resumeList{d, change}
		if n, out, msg := r.cli("", "export", "--resume", "--at", "1", dir); n == 0 {
			t.Errorf("used a different snapshot: %d %s %s", n, out, msg)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Errorf("changed folder: %v, %v", entries, err)
		}
	}
}

// An interrupted ordinary update can mention several commits. None of
// their files or directories may be pruned or overwritten by --resume.
func TestExportResumeEarlierFiles(t *testing.T) {
	r := newRig(t)
	r.write("a", "before")
	r.write("gone/b", "old")
	dir := t.TempDir()
	if n, _, msg := r.cli("", "export", dir); n != 0 {
		t.Fatal(msg)
	}
	r.write("a", "after")
	if _, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpDelete, Path: "gone", Base: r.seq()}, previewPut("c", "new"),
	}}); err != nil {
		t.Fatal(err)
	}
	info, err := r.drive.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// Same record as an older client, one commit partially applied over another.
	record := fmt.Sprintf(`{"drive":%q,"folder":"","epoch":%q,"seqs":[4,2],"done":false}`, info.ID, info.Epoch)
	mark := filepath.Join(dir, exportMark)
	if err := os.WriteFile(mark, []byte(record), 0o644); err != nil {
		t.Fatal(err)
	}
	n, out, msg := r.cli("", "export", "--resume", "--json", dir)
	var s exportSummary
	if n != ExitFailed || json.Unmarshal([]byte(out), &s) != nil || s.Seq != 4 || s.Removed != 0 || s.Written != 1 || !slices.Equal(s.Kept, []string{"a"}) {
		t.Fatalf("resume: %d %s %s", n, out, msg)
	}
	checkExportTree(t, dir, map[string]string{"a": "before", "gone/": "", "gone/b": "old", "c": "new"})
	if got, err := os.ReadFile(mark); err != nil || string(got) != record {
		t.Fatalf("lost the earlier record: %q %v", got, err)
	}
}

func TestExportResumeRequiresMatchingRecord(t *testing.T) {
	r := newRig(t)
	r.write("docs/file", "text")
	dir := folder(t, map[string]string{"mine": "local"})
	r.expect(ExitUsage, "", "--git", "export", "--resume", "--git", dir)
	r.expect(ExitUsage, "", "commit number", "export", "--resume", "--at", "3d", dir)
	if n, _, msg := r.cli("", "export", "--resume", "--at", "1", dir, "x/docs"); n != 0 {
		t.Fatal(msg)
	}
	info, err := r.drive.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	mark := filepath.Join(dir, exportMark)
	got, err := os.ReadFile(mark)
	if err != nil || !isExportMarker(mark, info) {
		t.Fatalf("not an export record for import: %v", err)
	}
	r.expect(ExitFailed, "", "another drive or folder", "export", "--resume", dir)
	for _, changed := range []string{
		strings.Replace(string(got), info.ID, "another", 1),
		strings.Replace(string(got), info.Epoch, "restored", 1),
		strings.TrimSuffix(string(got), "}") + `,"notes":"mine"}`,
		"my own notes",
	} {
		if err := os.WriteFile(mark, []byte(changed), 0o644); err != nil {
			t.Fatal(err)
		}
		if n, _, _ := r.cli("", "export", "--resume", "--at", "1", dir, "x/docs"); n != ExitFailed {
			t.Errorf("accepted changed record %q", changed)
		}
		if after, err := os.ReadFile(mark); err != nil || string(after) != changed {
			t.Fatalf("changed record %q, %v", after, err)
		}
	}
	checkExportTree(t, dir, map[string]string{"mine": "local", "file": "text"})
}

func TestExportResumeReplacedTemporaryFile(t *testing.T) {
	r := newRig(t)
	e := r.write("target", "drive")
	dir := folder(t, map[string]string{"other": "mine"})
	other := filepath.Join(dir, "other")
	when := time.Unix(600000000, 0)
	if err := os.Chtimes(other, when, when); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink("other", link); err != nil {
		t.Skip(err)
	}
	var replaced string
	var replaceErr error
	r.drive = duringBlock{r.drive, e.CID, func() error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if isExportTemp(entry) {
				replaced = filepath.Join(dir, entry.Name())
				replaceErr = os.Rename(link, replaced)
				return replaceErr
			}
		}
		return os.ErrNotExist
	}}
	n, out, msg := r.cli("", "export", "--resume", "--at", "1", dir)
	if runtime.GOOS == "windows" && replaceErr != nil {
		t.Skipf("Windows held the open file in place: %v", replaceErr)
	}
	if n != ExitFailed || !strings.Contains(out, "temporary file") {
		t.Fatalf("replacement: %d %s %s", n, out, msg)
	}
	if info, err := os.Stat(other); err != nil || !info.ModTime().Equal(when) {
		t.Errorf("link target changed: %v %v", info, err)
	}
	checkExportTree(t, dir, map[string]string{"other": "mine", filepath.Base(replaced): "other"})
}

func TestExportResumeReplacedBeforeWriting(t *testing.T) {
	for _, exists := range []bool{false, true} {
		if exists && runtime.GOOS == "windows" {
			continue // Windows may hold the open directory in place.
		}
		r := newRig(t)
		r.write("file", "data")
		dir := filepath.Join(t.TempDir(), "copy")
		if exists {
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		r.drive = resumeList{r.drive, func(*api.EntryPage) {
			if exists {
				if err := os.Rename(dir, dir+".old"); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}}
		n, out, msg := r.cli("", "export", "--resume", "--at", "1", dir)
		if n != ExitFailed {
			t.Errorf("%d %s %s", n, out, msg)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Errorf("wrote into new destination: %v, %v", entries, err)
		}
	}
}

func TestExportResumeRejectsOfflineModes(t *testing.T) {
	r := newRig(t)
	openDrive = func(context.Context, Env, string) (api.Drive, error) {
		t.Fatal("opened a drive for incompatible flags")
		return nil, nil
	}
	dir := t.TempDir()
	for _, flags := range [][]string{
		{"--resume", "--for-offline"}, {"--check-offline", "--resume"},
		{"--check-offline", "--compare-server", "--resume"},
		{"--resume", "--for-offline=false"}, {"--resume", "--compare-server=false"},
		{"--check-offline", "--resume=false"}, {"--resume=false"},
	} {
		r.expect(ExitUsage, "", "--resume", append([]string{"export", dir}, flags...)...)
	}
}

func TestExportResumeProtectsOfflineCopy(t *testing.T) {
	r := newRig(t)
	r.write("CON.txt", "original")
	dir := filepath.Join(t.TempDir(), "trip")
	if n, out, msg := r.cli("", "export", "--for-offline", dir); n != 0 {
		t.Fatalf("prepare: %d %s %s", n, out, msg)
	}
	r.expect(ExitFailed, "", "offline receipt", "export", "--resume", "--at", "1", dir)
	if n, out, msg := r.cli("", "export", "--check-offline", dir); n != 0 {
		t.Fatalf("offline copy changed: %d %s %s", n, out, msg)
	}
}
