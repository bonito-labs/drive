package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestOfflineCommands(t *testing.T) {
	r := newRig(t)
	base := r.write("Trip/CON.txt", "base")
	r.write("Other/skip", "unrelated")
	r.readOnly()
	dest := filepath.Join(t.TempDir(), "Trip")
	code, out, stderr := r.cli("", "export", "--for-offline", "--drive", "x", "--json", dest, "Trip")
	var s offlineSummary
	if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &s) != nil || s.Files != 1 || s.Folders != 1 || s.Receipt != offlineSidecar(s.To) || s.Seq == base.Rev {
		t.Fatalf("prepare: %d %q %q", code, out, stderr)
	}
	saved, err := os.ReadFile(offlineSidecar(dest))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(saved, []byte("actor")) || bytes.Contains(saved, []byte("laptop")) || bytes.Contains(saved, []byte("token")) {
		t.Fatal("unneeded identity data in receipt")
	}
	old := openDrive
	openDrive = func(context.Context, Env, string) (api.Drive, error) {
		t.Fatal("offline path attempted to open a server")
		return nil, nil
	}
	compare := func(want int, extra ...string) offlineReport {
		t.Helper()
		args := append([]string{"export", "--check-offline", "--json", dest}, extra...)
		code, out, stderr := r.cli("", args...)
		var report offlineReport
		if code != want || stderr != "" || json.Unmarshal([]byte(out), &report) != nil {
			t.Fatalf("compare: %d %q %q", code, out, stderr)
		}
		return report
	}
	clean := compare(0)
	if clean.ServerChecked || clean.ServerSeq != nil || clean.LocalCounts["matched"] != 2 || clean.Differences != 0 {
		t.Fatalf("local comparison: %+v", clean)
	}
	file := filepath.Join(dest, "_CON.txt")
	if err := os.WriteFile(file, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	local := compare(1)
	if local.ServerChecked || local.Differences != 1 || local.Rows[1].Rev != base.Rev || local.Rows[1].ID != base.ID || local.Rows[1].LocalStatus != "changed" {
		t.Fatalf("offline edit: %+v", local)
	}
	code, out, stderr = r.cli("", "export", "--check-offline", dest)
	if code != 1 || stderr != "" || !strings.Contains(out, "Server not checked") || !strings.Contains(out, fmt.Sprintf("%s rev %d", base.ID, base.Rev)) {
		t.Fatalf("offline text: %d %q %q", code, out, stderr)
	}
	openDrive = old
	// The mapped name of our local edit is now a different file on the drive.
	// It must not become the remote counterpart of that edit.
	added := r.write("Trip/_CON.txt", "new file")
	head := r.write(base.Path, "theirs")
	remote := compare(1, "--compare-server")
	row := remote.Rows[1]
	if !remote.ServerChecked || *remote.ServerSeq != head.Rev || remote.Differences != 2 || row.Rev != base.Rev || row.ID != base.ID ||
		row.LocalStatus != "changed" || row.ServerStatus != "changed" || row.CurrentRev != head.Rev || row.CurrentCID != head.CID {
		t.Fatalf("concurrent edits: %+v", remote)
	}
	if len(remote.Rows) != 3 || remote.Rows[2].ServerStatus != "extra" || remote.Rows[2].CurrentID != added.ID ||
		remote.Rows[2].ID != "" || remote.Rows[2].Local != "" || row.CurrentID != base.ID || row.ReplacementID != "" {
		t.Fatalf("confused a mapped path with a new server file: %+v", remote.Rows)
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "mine" ||
		r.read(base.Path) != "theirs" || r.read(added.Path) != "new file" || r.seq() != head.Rev {
		t.Fatalf("lost or published an edit: %q %v", got, err)
	}
	if got, err := os.ReadFile(s.Receipt); err != nil || !bytes.Equal(saved, got) {
		t.Fatalf("receipt changed: %v", err)
	}
}

func TestOfflineUsageCannotRefresh(t *testing.T) {
	r := newRig(t)
	openDrive = func(context.Context, Env, string) (api.Drive, error) {
		t.Fatal("opened the drive despite incompatible flags or missing receipt")
		return nil, nil
	}
	dir := t.TempDir()
	for _, args := range [][]string{
		{"--check-offline=false"}, {"--for-offline=false"}, {"--compare-server"},
		{"--for-offline", "--check-offline"}, {"--for-offline", "--compare-server"},
		{"--check-offline", "--at", "1"}, {"--for-offline", "--git", "repo"},
		{"--check-offline", "--drive", "x"}, {"--check-offline", "Drive:Trip"},
	} {
		code, out, stderr := r.cli("", append(append([]string{"export"}, args...), dir)...)
		if code != ExitUsage || out != "" || stderr == "" {
			t.Errorf("%q: %d %q %q", args, code, out, stderr)
		}
	}
	r.expect(1, "", "No offline receipt", "export", "--check-offline", dir)
	r.expect(1, "", "No offline receipt", "export", "--check-offline", "--compare-server", dir)
	if list, err := os.ReadDir(dir); err != nil || len(list) != 0 {
		t.Fatalf("usage changed the folder: %v %v", list, err)
	}
}

func TestOfflineReceiptValidation(t *testing.T) {
	r := newRig(t)
	r.write("Trips/Trip/CON.txt", "bytes")
	r.write("Trips/Trip/zero", "")
	receipt, _ := offlineServerBaseline(t, r.drive, "Trips/Trip")
	data, err := offlineBytes(receipt)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "trip")
	sidecar := offlineSidecar(dir)
	for _, change := range []func(*offlineReceipt){
		func(r *offlineReceipt) { r.Version++ },
		func(r *offlineReceipt) { r.Entries = nil },
		func(r *offlineReceipt) { r.Drive = "" },
		func(r *offlineReceipt) { r.Epoch = "" },
		func(r *offlineReceipt) { r.Seq-- },
		func(r *offlineReceipt) { r.Prefix = "Elsewhere" },
		func(r *offlineReceipt) { r.Part = "Trips/../Trip" },
		func(r *offlineReceipt) { r.Entries[0].Local = "Trip" },
		func(r *offlineReceipt) { r.Entries[0].Kind = api.File },
		func(r *offlineReceipt) { r.Entries[0].Size = 1 },
		func(r *offlineReceipt) { r.Entries[1].Path = "Trips/Trip/absent/file" },
		func(r *offlineReceipt) { r.Entries[1].Path = "Trips/Trip2/CON.txt" },
		func(r *offlineReceipt) { r.Entries[1].Kind = "link" },
		func(r *offlineReceipt) { r.Entries[1].Size = -1 },
		func(r *offlineReceipt) { r.Entries[1].CID = "broken" },
		func(r *offlineReceipt) { r.Entries[1].Rev = 0 },
		func(r *offlineReceipt) { r.Entries[1].ID = r.Entries[0].ID },
		func(r *offlineReceipt) { r.Entries[1].Path = r.Entries[2].Path },
		func(r *offlineReceipt) { r.Entries[1].Local = r.Entries[2].Local },
		func(r *offlineReceipt) { r.Entries[1].Local = "../outside" },
		func(r *offlineReceipt) { r.Entries[1].Local = "CON.txt" },
		func(r *offlineReceipt) { r.Entries[1].Local = "file:stream" },
		func(r *offlineReceipt) { r.Entries[1].Local = "C:\\outside" },
		func(r *offlineReceipt) { r.Entries[2].CID = r.Entries[1].CID },
	} {
		bad := receipt
		bad.Entries = slices.Clone(receipt.Entries)
		change(&bad)
		if err := validateOffline(bad); err == nil {
			t.Errorf("accepted malformed receipt %+v", bad)
		}
	}
	for _, invalid := range [][]byte{
		nil, []byte("{}"), data[:len(data)-1], append(slices.Clone(data), data...),
		bytes.Replace(data, []byte(`"version":1`), []byte(`"version":1,"version":1`), 1),
		bytes.Replace(data, []byte(`"version":1`), []byte(`"version":1,"unknown":0`), 1),
		bytes.Replace(data, []byte(receipt.Entries[1].CID), []byte(api.HashBlock([]byte("wrong"))), 1),
	} {
		if err := os.WriteFile(sidecar, invalid, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readOffline(dir); err == nil {
			t.Errorf("accepted damaged receipt %q", invalid)
		}
	}
	parent, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	if err := writeOffline(parent, filepath.Base(dir), receipt); err == nil {
		t.Fatal("overwrote an existing damaged receipt")
	}
}

func TestOfflineReceiptBlocksRefresh(t *testing.T) {
	r := newRig(t)
	dir := filepath.Join(t.TempDir(), "trip")
	if n, out, msg := r.cli("", "export", "--for-offline", dir); n != 0 {
		t.Fatalf("prepare: %d %s %s", n, out, msg)
	}
	r.write("later", "new")
	t.Chdir(dir)
	r.expect(ExitFailed, "", "offline receipt", "export", ".")
	r.expect(ExitFailed, "", "offline receipt", "export", "--git", dir)
	if n, out, msg := r.cli("", "export", "--check-offline", dir); n != 0 {
		t.Fatalf("offline copy changed: %d %s %s", n, out, msg)
	}
}
