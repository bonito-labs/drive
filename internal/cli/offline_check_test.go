//go:build unix

package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

func TestOfflineCheckCommand(t *testing.T) {
	c := computer{"BONITO_HOME": filepath.Join(t.TempDir(), "home #1?")}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	r := mountRecord{
		URL: server.URL, Server: "home", Drive: "team", DriveID: "drv_mem", Folder: filepath.Join(t.TempDir(), "Team"),
		state: filepath.Join(c["BONITO_HOME"], mountsFolder, "drv_mem"),
	}
	ctx := t.Context()
	d := apitest.NewMem("team").Open(apitest.Grant{Actor: api.Actor{User: "member"}})
	_, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpMkdir, Path: "empty"},
		{Kind: api.OpPut, Path: "p/doc", Content: &api.Content{Size: 1, Inline: []byte("x")}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	f, err := vfs.Open(ctx, vfs.Options{Drive: d, Dir: filepath.Join(r.state, "files")})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	check := func(code int, args ...string) result {
		t.Helper()
		got := c.run(append([]string{"offline", "check"}, args...)...)
		if got.status != code || calls.Load() != 0 {
			t.Fatalf("%q: %+v, %d requests", args, got, calls.Load())
		}
		return got
	}
	if got := check(ExitFailed, r.Folder, "empty"); got.out != "" || !strings.Contains(got.errOut, "mounted") {
		t.Fatalf("busy: %+v", got)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got := check(0, "--help"); !strings.Contains(got.out, "pinning") {
		t.Fatalf("help: %+v", got)
	}
	got := check(0, r.Folder, "empty", "--json")
	var report vfs.OfflineCheck
	if err := json.Unmarshal([]byte(got.out), &report); err != nil || report.Status != "verified" || report.FolderID == "" ||
		report.Verified != 0 || got.errOut != "" || strings.Contains(got.out, server.URL) {
		t.Fatalf("empty: %+v, %v", got, err)
	}
	if got := check(0, "--if-id", report.FolderID, r.Folder, "empty"); !strings.Contains(got.out, "Nothing is pinned") {
		t.Fatalf("human report: %+v", got)
	}
	check(ExitConflict, "--if-id", report.FolderID, r.Folder, "p")
	check(ExitUsage, "--if-id=", r.Folder, "empty")
	if got := check(ExitFailed, "--json", r.Folder, "p"); !strings.Contains(got.out, `"status": "missing"`) || got.errOut != "" {
		t.Fatalf("missing: %+v", got)
	}
	check(ExitUsage, "team", ".")
	check(ExitUsage, r.Folder, "../p")
	check(ExitNotFound, r.Folder, "gone")
	check(ExitNotFound, r.Folder+"-other", ".")
	c["BONITO_TOKEN"] = "synthetic"
	check(ExitDenied, r.Folder, ".")
	delete(c, "BONITO_TOKEN")
	var access agentAccess
	access.Server.Token = "synthetic"
	if err := access.save(c.config(t), "codex"); err != nil {
		t.Fatal(err)
	}
	c["CODEX_SESSION_ID"] = "test"
	check(ExitDenied, r.Folder, ".")
	delete(c, "CODEX_SESSION_ID")
	for _, change := range []func(*mountRecord){
		func(r *mountRecord) { r.Address = strings.TrimPrefix(server.URL, "http://") },
		func(r *mountRecord) { r.Instance = "unclean" },
		func(r *mountRecord) { r.As = "codex" },
		func(r *mountRecord) { r.Token = "another" },
		func(r *mountRecord) { r.Prefix = "p" },
		func(r *mountRecord) { r.DriveID = "other" },
		func(r *mountRecord) { r.Scope = "p" },
	} {
		other := r
		change(&other)
		if err := other.save(); err != nil {
			t.Fatal(err)
		}
		check(ExitFailed, r.Folder, "empty")
	}
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	mounts := filepath.Dir(r.state)
	if err := os.Rename(mounts, mounts+"-copy"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mounts+"-copy", mounts); err != nil {
		t.Fatal(err)
	}
	check(ExitFailed, r.Folder, "empty")
	if err := os.Remove(mounts); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(mounts+"-copy", mounts); err != nil {
		t.Fatal(err)
	}
	other := r
	other.DriveID = "other"
	other.state = filepath.Join(filepath.Dir(r.state), other.DriveID)
	if err := os.Mkdir(other.state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := other.save(); err != nil {
		t.Fatal(err)
	}
	check(ExitFailed, r.Folder, "empty")
	if _, err := os.Stat(r.Folder); !os.IsNotExist(err) {
		t.Fatal("created a mount point")
	}
}

// The former mount point may now hold a perfectly good exported copy.
// A matching receipt cannot supply a missing block in the mount's cache.
func TestOfflineCheckSeparatesExport(t *testing.T) {
	c := newComputer(t)
	drive := newRig(t)
	drive.write("Trip/notes", "contents")
	drive.readOnly()
	folder := filepath.Join(t.TempDir(), "Team")
	c.ok(t, "export", "--for-offline", "--drive", "x", folder)
	if got := c.run("offline", "check", folder, "."); got.status != ExitNotFound || !strings.Contains(got.errOut, "export --check-offline") {
		t.Fatalf("copy without a saved mount: %+v", got)
	}

	r := mountRecord{Drive: "x", DriveID: "drv_mem", Folder: folder,
		state: filepath.Join(c["BONITO_HOME"], mountsFolder, "drv_mem")}
	f, err := vfs.Open(t.Context(), vfs.Options{Drive: drive.drive, Dir: filepath.Join(r.state, "files")})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	got := c.run("offline", "check", "--json", folder, "Trip")
	var cache vfs.OfflineCheck
	if got.status != ExitFailed || json.Unmarshal([]byte(got.out), &cache) != nil || cache.Status != "missing" || cache.Missing != 1 {
		t.Fatalf("mount cache: %+v", got)
	}
	got = c.ok(t, "export", "--check-offline", "--json", folder)
	var copyReport offlineReport
	if json.Unmarshal([]byte(got.out), &copyReport) != nil || copyReport.ServerChecked || copyReport.LocalCounts["matched"] != 2 {
		t.Fatalf("export receipt: %+v", got)
	}
	if got := c.run("offline", "check", "--compare-server", folder, "."); got.status != ExitUsage {
		t.Fatalf("mount check accepted a server flag: %+v", got)
	}
}
