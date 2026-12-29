package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDiskSweepLiteralPath(t *testing.T) {
	for _, name := range []string{"storeA", "store[1]", "store["} {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			d, err := NewDisk(filepath.Join(parent, name, "blocks"))
			if err != nil {
				t.Fatal(err)
			}
			stale := filepath.Join(d.dir, "tmp", "block123456")
			other := filepath.Join(parent, "store1", "blocks", "tmp", "block987654")
			leaveFile(t, []byte("partial"), stale)
			leaveFile(t, []byte("keep"), other)

			d.sweep()
			if _, err := os.Stat(stale); !os.IsNotExist(err) {
				t.Errorf("stale block still present or inaccessible: %v", err)
			}
			if got, err := os.ReadFile(other); err != nil || string(got) != "keep" {
				t.Errorf("changed a sibling's temporary block: %q, %v", got, err)
			}
		})
	}
}
