//go:build unix

package vfs

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func offlineFiles(t *testing.T, files map[string]string) (*apitest.Mem, *rig) {
	t.Helper()
	m := apitest.NewMem("team")
	d := m.Open(apitest.Grant{Actor: actor("writer")})
	for _, path := range slices.Sorted(maps.Keys(files)) {
		content, err := api.Upload(bg, d, strings.NewReader(files[path]))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: path, Content: content}}}); err != nil {
			t.Fatal(err)
		}
	}
	return m, newRig(t, m, "reader")
}

func closeOffline(r *rig) {
	r.t.Helper()
	r.drive.partition(true)
	r.do(r.fs.Close())
	r.fs = nil
}

// Include directory times to catch even temporary WAL, shm and tmp changes.
func offlineDigest(t *testing.T, dir string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		fmt.Fprintln(h, path, info.Mode(), info.Size(), info.ModTime().UnixNano())
		if info.Mode().IsRegular() {
			file, err := os.Open(path)
			if err != nil {
				return err
			}
			defer file.Close()
			_, err = io.Copy(h, file)
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(h.Sum(nil))
}

func checkClosed(t *testing.T, r *rig, folder string) OfflineCheck {
	t.Helper()
	before := offlineDigest(t, r.dir)
	calls := r.drive.calls.Load()
	check, err := CheckOffline(t.Context(), r.dir, OfflineFolder{DriveID: "drv_mem", Path: folder})
	r.do(err)
	if before != offlineDigest(t, r.dir) || calls != r.drive.calls.Load() {
		t.Fatal("offline check touched state or called the drive")
	}
	return check
}

func TestOfflineCheckRAMOnly(t *testing.T) {
	const path, text = "project/notes", "only in memory"
	_, r := offlineFiles(t, map[string]string{path: text})
	r.fs.cache.SetLimit(0)
	r.waitRead(path, text)
	if !r.fs.cache.Has(api.HashBlock([]byte(text))) || r.fs.cache.Used() != 0 {
		t.Fatal("expected a memory hit with no disk copy")
	}
	closeOffline(r)
	check := checkClosed(t, r, "project")
	if check.Status != "missing" || check.Missing != 1 {
		t.Fatalf("reported memory-only file as %+v", check)
	}
	r.open()
	if data, err := r.read(path); err == nil || data != "" {
		t.Fatalf("offline restart read %q, %v", data, err)
	}
}

func TestOfflineCheckRestartAndEviction(t *testing.T) {
	block := strings.Repeat("b", api.BlockSize)
	files := map[string]string{
		"project/empty": "", "project/notes": "tail",
		"project/sub/repeated": block + block + "tail", "project/shared": block,
		"project-next/other": "outside",
	}
	m, r := offlineFiles(t, files)
	delete(files, "project-next/other")
	r.waitRead("project/sub/repeated", files["project/sub/repeated"])
	// Both shared and notes are readable from the already fetched blocks.
	closeOffline(r)
	r.do(os.WriteFile(filepath.Join(r.dir, "blocks", "tmp", "unfinished"), []byte("leave alone"), 0o600))
	got := checkClosed(t, r, "project")
	if got.Status != "verified" || got.Verified != 4 || got.VerifiedBytes != 3*api.BlockSize+8 ||
		got.FolderID == "" || got.DriveID != "drv_mem" || got.Epoch != "mem" || got.Seq != r.seq(m) {
		t.Fatalf("wrong selection or byte accounting: %+v", got)
	}
	if root := checkClosed(t, r, "."); root.Status != "missing" || root.Missing != 1 || root.Verified != 4 {
		t.Fatalf("wrong root: %+v", root)
	}
	r.open()
	for path, want := range files {
		data, err := r.read(path)
		if err != nil || data != want {
			t.Fatalf("offline restart %s: %d bytes, %v", path, len(data), err)
		}
	}
	r.fs.cache.SetLimit(0)
	closeOffline(r)
	if got := checkClosed(t, r, "project"); got.Status != "missing" || got.Missing != 3 || got.Verified != 1 {
		t.Fatalf("eviction left %+v", got)
	}
}

func TestOfflineCheckMixedAndUnsent(t *testing.T) {
	m, r := offlineFiles(t, map[string]string{
		"p/cached": "here", "p/absent": "not here", "p/unlisted": strings.Repeat("x", api.BlockSize+1),
	})
	r.waitRead("p/cached", "here")
	r.do(r.save("p/uploaded", "kept as a clean local file"))
	r.flush()
	// Seq() also includes acknowledged commits ahead of the saved cursor.
	r.waitFor("saved sequence", func() bool { return r.fs.Status().Seq == r.seq(m) })
	closeOffline(r)
	got := checkClosed(t, r, "p")
	if got.Status != "unknown" || got.Verified != 2 || got.Unknown != 1 || got.Missing != 1 {
		t.Fatalf("mixed files: %+v", got)
	}
	r.open()
	r.do(r.save("p/cached", "edited offline"))
	r.do(r.save("p/new", "created offline"))
	closeOffline(r)
	got = checkClosed(t, r, "p")
	if got.Status != "unknown" || got.Verified != 1 || got.Unknown != 3 || got.Missing != 1 {
		t.Fatalf("pending changes: %+v", got)
	}
	r.open()
	for path, want := range map[string]string{"p/cached": "edited offline", "p/new": "created offline", "p/uploaded": "kept as a clean local file"} {
		data, err := r.read(path)
		if err != nil || data != want {
			t.Fatalf("lost %s: %q, %v", path, data, err)
		}
	}
	if got := r.fs.Status().Unsent; got != 2 {
		t.Fatalf("unsent: %d", got)
	}
}

func TestOfflineCheckPathReuse(t *testing.T) {
	m, r := offlineFiles(t, map[string]string{"project/doc": "original"})
	r.waitRead("project/doc", "original")
	closeOffline(r)
	before := checkClosed(t, r, "project")
	d := m.Open(apitest.Grant{Actor: actor("writer")})
	e, err := d.Stat(bg, "project")
	r.do(err)
	_, err = d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: "moved"},
		{Kind: api.OpPut, Path: "project/doc", Content: &api.Content{Size: 3, Inline: []byte("new")}},
	}})
	r.do(err)
	r.drive.partition(false)
	r.open()
	r.waitFor("replacement", func() bool { return r.fs.Seq() == r.seq(m) })
	closeOffline(r)
	moved, after := checkClosed(t, r, "moved"), checkClosed(t, r, "project")
	if before.Status != "verified" || moved.Status != "verified" || moved.FolderID != before.FolderID ||
		after.FolderID == before.FolderID || after.Status != "missing" || after.Seq <= before.Seq {
		t.Fatalf("before %+v, moved %+v, replacement %+v", before, moved, after)
	}
	guard := OfflineFolder{DriveID: "drv_mem", Path: "project", IfID: before.FolderID}
	if _, err := CheckOffline(bg, r.dir, guard); api.CodeOf(err) != api.CodeStale {
		t.Fatalf("accepted a replacement folder: %v", err)
	}
}

func TestOfflineCheckRejectsUnsafeState(t *testing.T) {
	_, r := offlineFiles(t, map[string]string{"p/doc": "one"})
	if _, err := CheckOffline(bg, r.dir, OfflineFolder{DriveID: "drv_mem", Path: "p"}); !errors.Is(err, ErrBusy) {
		t.Fatalf("open mount: %v", err)
	}
	closeOffline(r)
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := CheckOffline(ctx, r.dir, OfflineFolder{DriveID: "drv_mem", Path: "p"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled check: %v", err)
	}
	refuse := func(dir, drive, folder string) {
		t.Helper()
		before := offlineDigest(t, r.dir)
		got, err := CheckOffline(bg, dir, OfflineFolder{DriveID: drive, Path: folder})
		if err == nil || got.Status == "verified" || before != offlineDigest(t, r.dir) {
			t.Fatalf("unsafe check of %s %s %s: %+v, %v", dir, drive, folder, got, err)
		}
	}
	refuse(filepath.Join(r.dir, "absent"), "drv_mem", "p")
	refuse(r.dir, "different", "p")
	for _, name := range []string{"", "..", "/p", "p/../p", ".git", "gone", "p/doc"} {
		refuse(r.dir, "drv_mem", name)
	}
	wal := filepath.Join(r.dir, journalFile+"-wal")
	r.do(os.WriteFile(wal, []byte("uncheckpointed"), 0o600))
	refuse(r.dir, "drv_mem", "p")
	r.do(os.Remove(wal))
	r.do(os.Remove(filepath.Join(r.dir, journalFile)))
	refuse(r.dir, "drv_mem", "p")
	r.do(os.Remove(filepath.Join(r.dir, "lock")))
	refuse(r.dir, "drv_mem", "p")
}

// Modify only the closed synthetic fixture, never an actual user's cache.
func offlineSQL(t *testing.T, file, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	res, err := db.Exec(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	if count, err := res.RowsAffected(); err != nil || count == 0 {
		t.Fatalf("fixture changed %d rows, %v", count, err)
	}
}

func TestOfflineCheckDamagedBytesAndManifest(t *testing.T) {
	block := strings.Repeat("a", api.BlockSize)
	_, r := offlineFiles(t, map[string]string{"p/large": block, "p/packed": "tail", "p/many": block + "tail"})
	r.waitRead("p/many", block+"tail")
	closeOffline(r)
	if got := checkClosed(t, r, "p"); got.Status != "verified" {
		t.Fatalf("fixture not ready: %+v", got)
	}
	large, small := api.HashBlock([]byte(block)), api.HashBlock([]byte("tail"))
	offlineSQL(t, filepath.Join(r.dir, journalFile), "UPDATE manifests SET blocks = ?", small+" "+large)
	if got := checkClosed(t, r, "p"); got.Unknown != 1 || got.Verified != 2 || got.Status != "unknown" {
		t.Fatalf("wrong order of valid hashes: %+v", got)
	}
	offlineSQL(t, filepath.Join(r.dir, "blocks", "small.db"), "UPDATE blocks SET data = zeroblob(length(data))")
	path := filepath.Join(r.dir, "blocks", large[:2], large)
	r.do(os.WriteFile(path, make([]byte, api.BlockSize), 0o600))
	if got := checkClosed(t, r, "p"); got.Missing != 2 || got.Unknown != 1 || got.Verified != 0 {
		t.Fatalf("same-size corruption: %+v", got)
	}
}

func TestOfflineCheckWriteFailure(t *testing.T) {
	text := strings.Repeat("x", api.MaxInline+1)
	_, r := offlineFiles(t, map[string]string{"p/doc": text})
	// A loose cache write now fails at CreateTemp. Reads still succeed.
	r.do(os.Remove(filepath.Join(r.dir, "blocks", "tmp")))
	r.waitRead("p/doc", text)
	if !r.fs.cache.Has(api.HashBlock([]byte(text))) || r.fs.cache.Used() != 0 {
		t.Fatal("expected failed cache write")
	}
	closeOffline(r)
	if got := checkClosed(t, r, "p"); got.Missing != 1 || got.Status != "missing" {
		t.Fatalf("reported an unwritten block: %+v", got)
	}
}

func TestOfflineCheckIncompleteListing(t *testing.T) {
	_, r := offlineFiles(t, map[string]string{"p/first": "x", "p/second": "x"})
	r.waitRead("p/second", "x")
	closeOffline(r)
	db := filepath.Join(r.dir, journalFile)
	offlineSQL(t, db, "UPDATE meta SET value = '1' WHERE key = 'seq'")
	if got := checkClosed(t, r, "p"); got.Status != "unknown" || got.Verified != 1 || got.Unknown != 1 {
		t.Fatalf("a revision ahead of the cursor: %+v", got)
	}
	offlineSQL(t, db, "UPDATE meta SET value = '2' WHERE key = 'seq'")
	offlineSQL(t, db, "UPDATE meta SET value = 'true' WHERE key = 'relist'")
	if got := checkClosed(t, r, "p"); got.Status != "unknown" || got.Incomplete == "" {
		t.Fatalf("needs relisting: %+v", got)
	}
	offlineSQL(t, db, "UPDATE meta SET value = 'other' WHERE key = 'prefix'")
	if _, err := CheckOffline(bg, r.dir, OfflineFolder{DriveID: "drv_mem", Path: "p"}); err == nil {
		t.Fatal("accepted changed scope")
	}
}

func TestOfflineCheckPendingDelete(t *testing.T) {
	_, r := offlineFiles(t, map[string]string{"p/doc": "x"})
	r.drive.partition(true)
	r.do(r.remove("p/doc"))
	closeOffline(r)
	if got := checkClosed(t, r, "p"); got.Status != "unknown" || got.Incomplete == "" {
		t.Fatalf("pending delete made a folder look empty: %+v", got)
	}
	r.open()
	if r.fs.Status().Unsent != 1 {
		t.Fatal("lost pending delete")
	}
}

func TestOfflineCheckBounds(t *testing.T) {
	files := map[string]string{}
	for i := range 32 {
		files[fmt.Sprintf("p/%d", i)] = "missing"
	}
	_, r := offlineFiles(t, files)
	closeOffline(r)
	if got := checkClosed(t, r, "p"); got.Missing != len(files) || len(got.Examples) != 5 {
		t.Fatalf("examples are not bounded: %+v", got)
	}
	offlineSQL(t, filepath.Join(r.dir, journalFile), `WITH RECURSIVE n(i) AS
		(VALUES(10000) UNION ALL SELECT i+1 FROM n WHERE i < 60000)
		INSERT INTO nodes SELECT i, '{}' FROM n`)
	if _, err := CheckOffline(bg, r.dir, OfflineFolder{DriveID: "drv_mem", Path: "p"}); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("did not refuse an oversized index: %v", err)
	}
}

// A 4 GiB logical file with just one repeated 4 MiB block. One read
// persists the manifest and all the distinct bytes needed for the check.
func BenchmarkOfflineCheckRepeated(b *testing.B) {
	m := apitest.NewMem("team")
	d := m.Open(apitest.Grant{Actor: actor("writer")})
	data := make([]byte, api.BlockSize)
	hash := api.HashBlock(data)
	if err := d.PutBlock(bg, hash, data); err != nil {
		b.Fatal(err)
	}
	content := &api.Content{Size: 4 << 30, Blocks: slices.Repeat([]string{hash}, 1024)}
	if _, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "p/doc", Content: content}}}); err != nil {
		b.Fatal(err)
	}
	r := newRig(b, m, "reader")
	ino, err := r.walk("p/doc")
	r.do(err)
	_, _, err = r.fs.Read(bg, ino, make([]byte, 1), 0)
	r.do(err)
	closeOffline(r)
	b.ReportAllocs()
	for b.Loop() {
		got, err := CheckOffline(bg, r.dir, OfflineFolder{DriveID: "drv_mem", Path: "p"})
		if err != nil || got.Status != "verified" || got.VerifiedBytes != content.Size {
			b.Fatalf("%+v, %v", got, err)
		}
	}
}

func TestOfflineCheckEditedBlock(t *testing.T) {
	const path = "p/movie"
	block := strings.Repeat("x", api.BlockSize)
	m, r := offlineFiles(t, map[string]string{path: block + "tail"})
	ino, err := r.walk(path)
	r.do(err)
	r.do(r.fs.Write(bg, ino, []byte("Y"), 0))
	r.flush()
	r.waitFor("edited block", func() bool { return r.fs.Status().Seq == r.seq(m) })
	closeOffline(r)
	// A sparse file is the right length but the last block still comes
	// from the old content. Only the first block was needed for the edit.
	if got := checkClosed(t, r, "p"); got.Status != "missing" || got.Missing != 1 {
		t.Fatalf("treated a sparse hole as bytes: %+v", got)
	}
	r.open()
	if _, err := r.read(path); err == nil {
		t.Fatal("unexpectedly read the uncached tail offline")
	}
	r.drive.partition(false)
	want := "Y" + block[1:] + "tail"
	r.waitRead(path, want)
	closeOffline(r)
	if got := checkClosed(t, r, "p"); got.Status != "verified" || got.VerifiedBytes != int64(len(want)) {
		t.Fatalf("mixed local and cached blocks: %+v", got)
	}
	r.open()
	got, err := r.read(path)
	if err != nil || got != want {
		t.Fatalf("offline edited file: %d bytes, %v", len(got), err)
	}
	closeOffline(r)
	files, err := os.ReadDir(filepath.Join(r.dir, "data"))
	r.do(err)
	if len(files) != 1 {
		t.Fatalf("need one local data file, got %d", len(files))
	}
	f, err := os.OpenFile(filepath.Join(r.dir, "data", files[0].Name()), os.O_WRONLY, 0)
	r.do(err)
	_, err = f.WriteAt([]byte("Z"), 0)
	r.do(err)
	r.do(f.Close())
	if got := checkClosed(t, r, "p"); got.Status != "missing" || got.Missing != 1 {
		t.Fatalf("accepted damaged local bytes: %+v", got)
	}
}

func TestOfflineCheckDamagedIndex(t *testing.T) {
	for _, query := range []string{
		"UPDATE nodes SET ino = ino + 10000 WHERE ino != 1",
		"UPDATE nodes SET node = json_set(node, '$.d', json('true')) WHERE json_extract(node, '$.n') = 'doc'",
	} {
		_, r := offlineFiles(t, map[string]string{"p/doc": "bytes"})
		r.waitRead("p/doc", "bytes")
		closeOffline(r)
		offlineSQL(t, filepath.Join(r.dir, journalFile), query)
		if got, err := CheckOffline(bg, r.dir, OfflineFolder{DriveID: "drv_mem", Path: "p"}); err == nil && got.Status == "verified" {
			t.Errorf("%s: reported %+v", query, got)
		}
	}
}

func TestOfflineCheckUnsafeCache(t *testing.T) {
	const small = "packed"
	large := strings.Repeat("x", api.MaxInline+1)
	_, r := offlineFiles(t, map[string]string{"p/doc": small, "p/bin": large})
	r.waitRead("p/doc", small)
	r.waitRead("p/bin", large)
	closeOffline(r)
	refuse := func() {
		t.Helper()
		before := offlineDigest(t, r.dir)
		got, err := CheckOffline(bg, r.dir, OfflineFolder{DriveID: "drv_mem", Path: "p"})
		if err == nil || got.Status == "verified" || before != offlineDigest(t, r.dir) {
			t.Fatalf("accepted or modified unsafe cache: %+v, %v", got, err)
		}
	}
	wal := filepath.Join(r.dir, "blocks", "small.db-wal")
	r.do(os.WriteFile(wal, []byte("unfinished"), 0o600))
	refuse()
	r.do(os.Remove(wal))
	hash := api.HashBlock([]byte(large))
	path := filepath.Join(r.dir, "blocks", hash[:2], hash)
	r.do(os.Rename(path, path+"-other"))
	r.do(os.Symlink(path+"-other", path))
	refuse()
}

func TestOfflineCheckStagedFile(t *testing.T) {
	const text = "staged bytes"
	m, r := offlineFiles(t, map[string]string{"p/other": text})
	r.waitRead("p/other", text)
	r.do(r.save("p/.env.stage", text))
	r.do(r.move("p/.env.stage", "p/saved"))
	r.flush()
	r.waitFor("sent staged file", func() bool { return r.fs.Status().Seq == r.seq(m) })
	closeOffline(r)
	if got := checkClosed(t, r, "p"); got.Status != "verified" || got.Verified != 2 {
		t.Fatalf("moved from a local-only name: %+v", got)
	}
	// With the clean local file gone, loadData falls back to the cache.
	files, err := os.ReadDir(filepath.Join(r.dir, "data"))
	r.do(err)
	if len(files) != 1 {
		t.Fatalf("expected the local file, got %d", len(files))
	}
	r.do(os.Remove(filepath.Join(r.dir, "data", files[0].Name())))
	if got := checkClosed(t, r, "p"); got.Status != "verified" || got.Verified != 2 {
		t.Fatalf("identical cached content: %+v", got)
	}
	r.open()
	data, err := r.read("p/saved")
	if err != nil || data != text {
		t.Fatalf("offline fallback: %q, %v", data, err)
	}
}

func TestOfflineCheckSelectedFolder(t *testing.T) {
	_, r := offlineFiles(t, map[string]string{"p/doc": "x"})
	r.waitRead("p/doc", "x")
	r.drive.partition(true)
	r.do(r.mkdir("other"))
	r.do(r.save("other/pending", "private work"))
	closeOffline(r)
	if got := checkClosed(t, r, "p"); got.Status != "verified" || got.Verified != 1 {
		t.Fatalf("an unrelated new folder affected the selection: %+v", got)
	}
	if got := checkClosed(t, r, "other"); got.Status != "unknown" || got.Unknown != 1 {
		t.Fatalf("new folder: %+v", got)
	}
	r.open()
	r.do(r.move("p/doc", "other/doc"))
	closeOffline(r)
	if got := checkClosed(t, r, "p"); got.Status != "unknown" || got.Incomplete == "" {
		t.Fatalf("pending move looked like an empty folder: %+v", got)
	}
}

func TestOfflineCheckPartialWrite(t *testing.T) {
	_, r := offlineFiles(t, map[string]string{"p/doc": "abcdef"})
	r.drive.partition(true)
	ino, err := r.walk("p/doc")
	r.do(err)
	r.do(r.fs.Write(bg, ino, []byte("XY"), 2))
	r.do(r.fs.Sync(bg, ino))
	closeOffline(r)
	if got := checkClosed(t, r, "p"); got.Status != "unknown" || got.Unknown != 1 || got.VerifiedBytes != 0 {
		t.Fatalf("partial offline edit: %+v", got)
	}
	r.open()
	buf := make([]byte, 2)
	n, _, err := r.fs.Read(bg, ino, buf, 2)
	if err != nil || n != 2 || string(buf) != "XY" {
		t.Fatalf("lost offline bytes: %q, %v", buf, err)
	}
	if _, err := r.read("p/doc"); err == nil {
		t.Fatal("fixture has no missing range")
	}
}
