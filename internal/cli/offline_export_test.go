package cli

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestPrepareOfflineFrozenSnapshot(t *testing.T) {
	r := newRig(t)
	r.readOnly()
	ctx := t.Context()
	when := time.Date(2025, 1, 2, 3, 4, 5, 123456700, time.UTC)
	r.mem.SetClock(func() time.Time { return when })
	original := r.write("Trip/CON.txt", "base")
	collision := r.write("Trip/_CON.txt", "other")
	marker := r.write("Trip/.bonito-export", "user data")
	big := strings.Repeat("\x00", api.BlockSize) + "\xff"
	payload := r.write("Trip/deep/big.bin", big)
	zero := r.write("Trip/zero", "")
	r.write("Other/control", "not selected")
	if _, err := r.seed.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMkdir, Path: "Trip/empty"}}}); err != nil {
		t.Fatal(err)
	}
	root, err := r.seed.Stat(ctx, "Trip")
	if err != nil {
		t.Fatal(err)
	}
	info, err := r.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Another writer edits a file and moves its parent after we select
	// the snapshot. The read-only export must fetch the earlier bytes.
	r.write("Trip/CON.txt", "next")
	if _, err := r.seed.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{
		Kind: api.OpMove, ID: root.ID, Base: root.Rev, To: "Moved",
	}}}); err != nil {
		t.Fatal(err)
	}
	head := r.seq()
	dest := filepath.Join(t.TempDir(), "work")
	got, err := prepareOffline(ctx, pages{r.drive}, info, dest, "Trip")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := readOffline(dest)
	if err != nil || !reflect.DeepEqual(saved, got) {
		t.Fatalf("receipt round trip: %v, %+v", err, saved)
	}
	if got.Drive != info.ID || got.Seq != info.Seq || got.Epoch != info.Epoch || got.Part != "Trip" || len(got.Entries) != 8 {
		t.Fatalf("wrong snapshot: %+v", got)
	}
	byLocal := map[string]offlineEntry{}
	for _, e := range got.Entries {
		byLocal[e.Local] = e
	}
	for local, entry := range map[string]api.Entry{
		".": root, "_CON.txt": original, "_CON (2).txt": collision, ".bonito-export (2)": marker,
		"deep/big.bin": payload, "zero": zero,
	} {
		if byLocal[local] != offlineItem(entry, local) {
			t.Errorf("%s: %+v, want %+v", local, byLocal[local], entry)
		}
	}
	for local, want := range map[string]string{
		"_CON.txt": "base", "_CON (2).txt": "other", ".bonito-export (2)": "user data", "deep/big.bin": big, "zero": "",
	} {
		file := filepath.Join(dest, local)
		if data, err := os.ReadFile(file); err != nil || string(data) != want {
			t.Errorf("%s: %d bytes, %v", local, len(data), err)
		}
		if st, err := os.Stat(file); err != nil || !st.ModTime().Equal(when) {
			t.Errorf("%s timestamp: %v, %v", local, st, err)
		}
	}
	if st, err := os.Stat(filepath.Join(dest, "empty")); err != nil || !st.IsDir() {
		t.Errorf("empty folder: %v", err)
	}
	if children, err := os.ReadDir(dest); err != nil || len(children) != 6 {
		t.Errorf("unexpected files in user tree: %v %v", children, err)
	}
	if r.seq() != head || r.read("Moved/CON.txt") != "next" {
		t.Fatal("export changed the drive")
	}
}

func TestPrepareOfflineShortNamesAndRetry(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	files := map[string]string{
		"LONGFILE-FOR-WORK.TXT": "long", "LONGFI~1.TXT": "short",
		"DIRECTORY-FOR-WORK/child": "nested", "DIRECT~1/child": "alias",
	}
	const part = "Trip[2026]"
	for name, data := range files {
		r.write(part+"/"+name, data)
	}
	info, err := r.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "work")
	baseline, err := prepareOffline(ctx, r.drive, info, dest, part)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range files {
		if data, err := os.ReadFile(filepath.Join(dest, name)); err != nil || string(data) != want {
			t.Errorf("%s: got %q, %v", name, data, err)
		}
	}
	file := filepath.Join(dest, "LONGFI~1.TXT")
	if err := os.WriteFile(file, []byte("offline"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.write(part+"/LONGFI~1.TXT", "remote")
	info, err = r.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := prepareOffline(ctx, r.drive, info, dest, part); err == nil {
		t.Fatal("refreshed a completed export")
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "offline" {
		t.Errorf("lost edit: %q, %v", data, err)
	}
	if saved, err := readOffline(dest); err != nil || !reflect.DeepEqual(saved, baseline) {
		t.Errorf("changed the original receipt: %+v, %v", saved, err)
	}
	if r.read(part+"/LONGFI~1.TXT") != "remote" || r.seq() != info.Seq {
		t.Error("changed the remote file")
	}
}

func TestPrepareOfflineEmpty(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	initial, err := r.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.seed.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMkdir, Path: "Trip/hollow"}}}); err != nil {
		t.Fatal(err)
	}
	// Seq zero must stay empty even after the first commit.
	dest := filepath.Join(t.TempDir(), "empty")
	got, err := prepareOffline(ctx, r.drive, initial, dest, "")
	if err != nil || got.Entries == nil || len(got.Entries) != 0 {
		t.Fatalf("empty drive: %+v, %v", got, err)
	}
	scoped := r.mem.Open(apitest.Grant{Actor: api.Actor{User: "reader"}, Prefix: "Trip/hollow", ReadOnly: true})
	info, err := scoped.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	folder, err := scoped.Stat(ctx, info.Prefix)
	if err != nil {
		t.Fatal(err)
	}
	dest = filepath.Join(t.TempDir(), "work")
	if _, err := prepareOffline(ctx, scoped, info, dest, "Trip"); err == nil {
		t.Fatal("accepted a folder above the access prefix")
	}
	got, err = prepareOffline(ctx, scoped, info, dest, info.Prefix)
	if err != nil || len(got.Entries) != 1 || got.Entries[0] != offlineItem(folder, ".") {
		t.Fatalf("empty selection: %+v, %v", got, err)
	}
	if children, err := os.ReadDir(dest); err != nil || len(children) != 0 {
		t.Errorf("expected empty user tree: %v %v", children, err)
	}
}

type offlineExportFault struct {
	api.Drive
	onManifest        func(*api.Manifest)
	corrupt, restored bool
}

func (d offlineExportFault) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	m, err := d.Drive.Manifest(ctx, id, rev)
	if err == nil {
		d.onManifest(&m)
	}
	return m, err
}

func (d offlineExportFault) ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	if d.corrupt {
		return io.NopCloser(strings.NewReader("xxxx")), nil
	}
	return d.Drive.ReadBlock(ctx, hash, offset, length)
}

func (d offlineExportFault) Info(ctx context.Context) (api.DriveInfo, error) {
	info, err := d.Drive.Info(ctx)
	if d.restored {
		info.Epoch = "restored"
	}
	return info, err
}

func TestPrepareOfflineRefusesPartialOrOccupied(t *testing.T) {
	for _, why := range []string{
		"existing file", "empty folder", "existing folder", "existing receipt", "late receipt", "new local file",
		"edited first file", "damaged block", "wrong revision", "restored", "interrupted",
	} {
		t.Run(why, func(t *testing.T) {
			r := newRig(t)
			r.write("a", "base")
			r.write("b", "next")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			info, err := r.drive.Info(ctx)
			if err != nil {
				t.Fatal(err)
			}
			dest := filepath.Join(t.TempDir(), "work")
			sidecar := offlineSidecar(dest)
			a := filepath.Join(dest, "a")
			preserve := ""
			saveMine := func(name string) {
				if err := os.WriteFile(name, []byte("mine"), 0o600); err != nil {
					t.Fatal(err)
				}
				preserve = name
			}
			switch why {
			case "existing file":
				saveMine(dest)
			case "empty folder", "existing folder":
				if err := os.Mkdir(dest, 0o700); err != nil {
					t.Fatal(err)
				}
				if why == "existing folder" {
					saveMine(a)
				}
			case "existing receipt":
				saveMine(sidecar)
			}
			d := offlineExportFault{Drive: r.drive, corrupt: why == "damaged block", restored: why == "restored"}
			d.onManifest = func(m *api.Manifest) {
				switch {
				case why == "new local file" && m.Entry.Path == "a":
					saveMine(a)
				case why == "edited first file" && m.Entry.Path == "b":
					saveMine(a)
				case why == "late receipt" && m.Entry.Path == "b":
					saveMine(sidecar)
				case why == "wrong revision":
					m.Entry.Rev++
				case why == "interrupted" && m.Entry.Path == "b":
					cancel()
				}
			}
			if _, err := prepareOffline(ctx, d, info, dest, ""); err == nil {
				t.Fatal("accepted an incomplete export")
			}
			if (why == "edited first file" || why == "new local file" || why == "late receipt") && preserve == "" {
				t.Fatal("did not exercise the race")
			}
			if preserve != "" {
				if data, err := os.ReadFile(preserve); err != nil || string(data) != "mine" {
					t.Fatalf("lost local edit %s: %q, %v", preserve, data, err)
				}
			}
			if preserve != sidecar {
				if _, err := os.Lstat(sidecar); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("published incomplete receipt: %v", err)
				}
			}
			if why == "empty folder" {
				if entries, err := os.ReadDir(dest); err != nil || len(entries) != 0 {
					t.Fatalf("changed an existing empty folder: %v, %v", entries, err)
				}
			}
			if why == "existing receipt" {
				if _, err := os.Lstat(dest); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("created a tree: %v", err)
				}
			}
			if why == "interrupted" {
				if data, err := os.ReadFile(a); err != nil || string(data) != "base" {
					t.Fatalf("removed partial work: %q, %v", data, err)
				}
			}
			if r.seq() != info.Seq || r.read("a") != "base" || r.read("b") != "next" {
				t.Fatal("failed preparation changed the drive")
			}
		})
	}
}
