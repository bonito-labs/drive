package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// Older Windows exports stored .?card as ._card and left _._card alone.
// Now .?card gets _._card. The person's edit to that second file (clearing
// it) matches the old bytes of the first file, so hashing cannot disambiguate.
func TestExportLegacyNameCollision(t *testing.T) {
	r := newRig(t)
	r.write(".?card", "")
	r.write("_._card", "personal draft")
	info, err := r.drive.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf(`{"drive":%q,"folder":"","epoch":%q,"seqs":[2],"done":true}`, info.ID, info.Epoch)
	dir := folder(t, map[string]string{exportMark: record, "._card": "", "_._card": ""})
	check := func() {
		t.Helper()
		r.expect(ExitFailed, "", "new folder", "export", dir)
		if files, err := os.ReadDir(dir); err != nil || len(files) != 3 {
			t.Fatalf("changed the tree: %v %v", files, err)
		}
		for name, want := range map[string]string{exportMark: record, "._card": "", "_._card": ""} {
			if data, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(data) != want {
				t.Fatalf("changed %s: %q %v", name, data, err)
			}
		}
	}
	check() // Repeating the same commit must not silently adopt the new names.
	r.write(".?card", "updated remotely")
	check()
	check()
}

func TestExportLegacyOrdinaryNames(t *testing.T) {
	r := newRig(t)
	r.write("note", "old")
	info, err := r.drive.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf(`{"drive":%q,"folder":"","epoch":%q,"seqs":[1],"done":true}`, info.ID, info.Epoch)
	dir := folder(t, map[string]string{exportMark: record, "note": "old"})
	r.write("note", "new")
	if n, out, msg := r.cli("", "export", dir); n != 0 {
		t.Fatalf("refresh: %d %s %s", n, out, msg)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "note")); err != nil || string(data) != "new" {
		t.Fatalf("not refreshed: %q %v", data, err)
	}
	want := strings.Replace(record, "[1]", "[2]", 1)
	if got, err := os.ReadFile(filepath.Join(dir, exportMark)); err != nil || string(got) != want {
		t.Fatalf("ordinary marker changed format: %q %v", got, err)
	}
	if !isExportMarker(filepath.Join(dir, exportMark), info) {
		t.Fatal("import no longer recognizes the updated marker")
	}
}

func TestExportNameLayout(t *testing.T) {
	entries := []api.Entry{{Path: ".?card"}, {Path: "_._card"}}
	for _, host := range []string{"windows", "linux"} {
		_, _, layoutID := planNames(entries, "", host)
		for _, previous := range []string{"", "linux", "windows"} {
			var state exportState
			if previous != "" {
				state.Names = exportLayout(previous)
			}
			if err := state.checkNames(layoutID); (err == nil) != (previous == host) {
				t.Errorf("previous %q, current %q: %v", previous, host, err)
			}
		}
	}
	stem := strings.Repeat("a", 254)
	_, _, layoutID := planNames([]api.Entry{{Path: stem + "b"}, {Path: stem + "B"}}, "", "linux")
	if layoutID == "" {
		t.Fatal("shortened collision has no layout")
	}
}
