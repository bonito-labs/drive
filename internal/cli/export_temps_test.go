package cli

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestExportRecoveryKeepsUserFiles(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir("sub", 0o755); err != nil {
		t.Fatal(err)
	}
	partial := filepath.Join("sub", exportTemp+api.NewKey())
	if err := root.WriteFile(partial, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	valid := strings.Repeat("A", 26)
	keep := []string{
		exportTemp + "x",
		exportTemp + valid + ".txt",
		exportTemp + "A" + valid,
		exportTemp + strings.ToLower(valid),
		exportTemp + valid[:25] + "0",
		filepath.Join("sub", exportTemp+"user-draft.txt"),
	}
	for _, p := range keep {
		if err := root.WriteFile(p, []byte("mine"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removeTemps(root)
	if _, err := root.Lstat(partial); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("interrupted download remains: %v", err)
	}
	for _, p := range keep {
		if got, err := root.ReadFile(p); err != nil || string(got) != "mine" {
			t.Errorf("lost user file %q: %q, %v", p, got, err)
		}
	}
}

func TestExportRefusesUnmarkedFolderWithUserDraft(t *testing.T) {
	dir := t.TempDir()
	left := filepath.Join(dir, exportTemp+api.NewKey())
	if err := os.WriteFile(left, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, earlier, err := readExport(dir, api.DriveInfo{}, ""); err != nil || earlier {
		t.Fatalf("interrupted first export: earlier=%v, err=%v", earlier, err)
	}
	if err := os.WriteFile(filepath.Join(dir, exportTemp+"user-draft.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readExport(dir, api.DriveInfo{}, ""); err == nil {
		t.Fatal("accepted a folder with a user draft")
	}
}
