package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestExportMarkerHeldOpen(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	before := exportState{Drive: "probe", Epoch: "same", Seqs: []int64{1}, Done: true}
	after := exportState{Drive: "probe", Epoch: "same", Seqs: []int64{2, 1}}
	if err := writeExport(root, before); err != nil {
		t.Fatal(err)
	}
	check := func(want exportState) {
		t.Helper()
		expected, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := root.ReadFile(exportMark); err != nil || !bytes.Equal(got, expected) {
			t.Fatalf("marker = %q, %v, want %q", got, err, expected)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != exportMark {
			t.Fatalf("unexpected files after marker replacement: %v, %v", entries, err)
		}
	}
	check(before)
	// On Windows os.Open permits reading and writing, but denies delete sharing.
	held, err := os.Open(filepath.Join(dir, exportMark))
	if err != nil {
		t.Fatal(err)
	}
	err = writeExport(root, after)
	if closeErr := held.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err == nil {
		t.Fatal("replaced a held marker")
	}
	check(before)
	if err := writeExport(root, after); err != nil {
		t.Fatal(err)
	}
	check(after)
}
