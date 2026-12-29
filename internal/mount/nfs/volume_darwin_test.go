package nfs

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVolume(t *testing.T) {
	for name, want := range map[string]string{
		"Field notes": "Field notes", "Café notes": "Cafe notes", "a/b:c\nd": "a-b-c-d", "研究ノート": "Bonito",
		"ملاحظات": "Bonito", "Recipes 🍲": "Recipes", "": "Bonito", "..": "Bonito",
	} {
		if got := volume(name); got != want {
			t.Errorf("%q becomes %q, want %q", name, got, want)
		}
	}
}

func TestMountAnyName(t *testing.T) {
	if os.Getenv("BONITO_TEST_MOUNT") != "1" {
		t.Skip("set BONITO_TEST_MOUNT=1 to mount for real")
	}
	for _, name := range []string{"Café notes", "ملاحظات", "研究ノート", "Recipes 🍲"} {
		s, err := Serve(Options{UID: uint32(os.Getuid()), GID: uint32(os.Getgid()), FS: newMem(), Name: name})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		dir := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := s.Mount(t.Context(), dir); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if err := Unmount(t.Context(), s.Source(), true); err != nil {
			t.Error(err)
		}
	}
}
