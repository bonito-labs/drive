package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func checkOfflineLocalRows(t *testing.T, dir string, entries []offlineEntry, want ...string) []offlineRow {
	t.Helper()
	rows, err := compareOfflineLocal(t.Context(), dir, offlineReceipt{Entries: entries})
	if err != nil || len(rows) != len(want) {
		t.Fatalf("check %s: %+v, %v; want %v", dir, rows, err, want)
	}
	for i, row := range rows {
		if got := row.Local + "=" + row.LocalStatus; got != want[i] {
			t.Fatalf("row %d: %+v, want %s", i, row, want[i])
		}
	}
	return rows
}

func TestOfflineLocalContentAndTimestamps(t *testing.T) {
	dir := folder(t, map[string]string{"zero": ""})
	name := filepath.Join(dir, "_CON.txt")
	payload := bytes.Repeat([]byte{0x8c}, api.BlockSize+1)
	first := api.HashBlock(payload[:api.BlockSize])
	size := int64(len(payload))
	cid := api.ContentID(size, []string{first, api.HashBlock(payload[api.BlockSize:])})
	baseline := []offlineEntry{
		{Local: "zero", Kind: api.File, CID: api.ContentID(0, nil)},
		{Local: "_CON.txt", Path: "Trip/CON.txt", Kind: api.File, ID: "original", Rev: 11, Size: size, CID: cid},
	}
	write := func() {
		t.Helper()
		if err := os.WriteFile(name, payload, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	checkOfflineLocalRows(t, dir, baseline, "_CON.txt=matched", "zero=matched")

	// A touch changes only the time. Then edit just the last block and
	// deliberately restore the same time and size.
	stamp := time.Unix(1500000000, 0)
	touch := func() {
		t.Helper()
		if err := os.Chtimes(name, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	touch()
	checkOfflineLocalRows(t, dir, baseline, "_CON.txt=matched", "zero=matched")
	payload[api.BlockSize]++
	write()
	touch()
	got := checkOfflineLocalRows(t, dir, baseline, "_CON.txt=changed", "zero=matched")[0]
	newCID := api.ContentID(size, []string{first, api.HashBlock(payload[api.BlockSize:])})
	if got.offlineEntry != baseline[1] || got.LocalCID != newCID {
		t.Fatalf("lost the original identity or missed the last block: %+v", got)
	}
	if info, err := os.Stat(name); err != nil || !info.ModTime().Equal(stamp) {
		t.Fatalf("timestamp after check: %v %v", info, err)
	}
	if data, err := os.ReadFile(name); err != nil || !bytes.Equal(data, payload) {
		t.Fatalf("edited bytes after check: %d bytes, %v", len(data), err)
	}
}

func TestOfflineLocalRenamesAndEmptyFolders(t *testing.T) {
	dir := folder(t, map[string]string{"old.txt": "same"})
	empty := filepath.Join(dir, "empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	baseline := []offlineEntry{
		{Local: ".", Path: "Trip", ID: "top", Kind: api.Folder, Rev: 1},
		{Local: "empty", Path: "Trip/empty", ID: "dir", Kind: api.Folder, Rev: 2},
		{Local: "old.txt", Path: "Trip/old.txt", ID: "text", Kind: api.File, Rev: 3, Size: 4, CID: api.HashBlock([]byte("same"))},
	}
	checkOfflineLocalRows(t, dir, baseline, ".=matched", "empty=matched", "old.txt=matched")
	if err := os.Rename(filepath.Join(dir, "old.txt"), filepath.Join(dir, "new.txt")); err != nil {
		t.Fatal(err)
	}
	// Two steps guarantee the new spelling even on a case-insensitive volume.
	staging := filepath.Join(dir, "staging")
	if err := os.Rename(empty, staging); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staging, filepath.Join(dir, "EMPTY")); err != nil {
		t.Fatal(err)
	}
	rows := checkOfflineLocalRows(t, dir, baseline, ".=matched", "EMPTY=extra", "empty=missing", "new.txt=extra", "old.txt=missing")
	if rows[1].Kind != api.Folder || rows[3].ID != "" || rows[3].Rev != 0 || rows[4].offlineEntry != baseline[2] {
		t.Fatalf("inferred a rename or lost original metadata: %+v", rows)
	}
}

func TestOfflineLocalKindsAndRoot(t *testing.T) {
	dir := folder(t, map[string]string{"now-dir/child": "new", "now-file": "new"})
	baseline := []offlineEntry{
		{Local: "now-dir", Kind: api.File},
		{Local: "now-file", Kind: api.Folder},
		{Local: "now-file/child", Kind: api.File},
	}
	checkOfflineLocalRows(t, dir, baseline, "now-dir=changed", "now-dir/child=extra", "now-file=changed", "now-file/child=missing")
	for _, name := range []string{"now-file", "absent"} {
		if _, err := compareOfflineLocal(t.Context(), filepath.Join(dir, name), offlineReceipt{}); err == nil {
			t.Errorf("accepted %s as an offline folder", name)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := compareOfflineLocal(ctx, dir, offlineReceipt{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
}

func TestOfflineLocalSkipsLinks(t *testing.T) {
	target := folder(t, map[string]string{"outside": "must not be read", "other": "must not be listed"})
	dir := t.TempDir()
	link := filepath.Join(dir, "folder")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("directory links unavailable: %v", err)
	}
	baseline := []offlineEntry{
		{Local: "folder", Kind: api.Folder},
		{Local: "folder/outside", Kind: api.File},
	}
	rows := checkOfflineLocalRows(t, dir, baseline, "folder=unreadable", "folder/outside=unreadable")
	if rows[1].LocalCID != "" || rows[1].Problem == "" {
		t.Fatalf("link target: %+v", rows[1])
	}
	if _, err := compareOfflineLocal(t.Context(), link+string(os.PathSeparator), offlineReceipt{}); err == nil {
		t.Fatal("accepted a link as an offline root")
	}
}

func TestOfflineLocalShortNameAndExtraMarker(t *testing.T) {
	// On volumes with 8.3 names, opening longfi~1.txt may succeed. Only
	// the actual directory entry should count, even for identical bytes.
	dir := folder(t, map[string]string{"LongFileName.txt": "same", ".bonito-export": "local"})
	baseline := []offlineEntry{{Local: "longfi~1.txt", Kind: api.File, Size: 4, CID: api.HashBlock([]byte("same"))}}
	checkOfflineLocalRows(t, dir, baseline, ".bonito-export=extra", "LongFileName.txt=extra", "longfi~1.txt=missing")
}

// An editor can replace the file between listing it and opening it. Keep
// both objects alive and set identical times to exercise the identity check.
func TestOfflineLocalReplacementDuringRead(t *testing.T) {
	dir := folder(t, map[string]string{"draft": "same"})
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	before, err := root.Lstat("draft")
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Rename("draft", "previous"); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("draft", []byte("edit"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := root.Chtimes("draft", before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	s := offlineScan{ctx: t.Context()}
	if cid, err := s.hashFile(root, "draft", before); err == nil || cid != "" {
		t.Fatalf("checked a replacement as the listed file: %q, %v", cid, err)
	}
}
