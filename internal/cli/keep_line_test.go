package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// Writing over the file would leave it empty on a full disk.
func TestKeepLineReplacesTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "listen")
	at := func(line string) os.FileInfo {
		t.Helper()
		if err := keepLine(path, line); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != line+"\n" {
			t.Fatalf("%q %v", got, err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	one := at("127.0.0.1:1")
	if !os.SameFile(one, at("127.0.0.1:1")) {
		t.Error("the same address was written again")
	}
	if os.SameFile(one, at("127.0.0.1:2")) {
		t.Error("the file was written over")
	}
}
