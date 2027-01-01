package sharedlog

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRestoreReadsEachChunkOnce(t *testing.T) {
	for _, tt := range []struct {
		name  string
		seeds []uint64
		gets  int
	}{
		{"repeated", []uint64{1, 2, 2, 3}, 3},
		{"distinct", []uint64{1, 2, 3, 4}, 4},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newCounted()
			l := connect(t, b, Options{})
			data := save(t, l, 1, tt.seeds...)
			s, err := l.Latest(t.Context())
			must(t, err)
			file := filepath.Join(t.TempDir(), "db")
			b.take()
			must(t, l.Restore(t.Context(), s, file))
			gets := 0
			for _, call := range b.take() {
				if strings.HasPrefix(call, "get "+chunkDir) {
					gets++
				}
			}
			if gets != tt.gets {
				t.Errorf("got %d chunk reads, want %d", gets, tt.gets)
			}
			got, err := os.ReadFile(file)
			must(t, err)
			if !bytes.Equal(got, data) {
				t.Error("the file is not the one that was saved")
			}
		})
	}
}

func TestRestoreChecksLastChunkSize(t *testing.T) {
	b := newCounted()
	l := connect(t, b, Options{})
	save(t, l, 1, 1, 2)
	s, err := l.Latest(t.Context())
	must(t, err)
	m, err := l.manifest(t.Context(), s.Name)
	must(t, err)
	// The last chunk is one page shorter than the first, even if named alike.
	m.chunks[1] = m.chunks[0]
	must(t, b.Put(t.Context(), s.Name, m.encode()))

	dir := t.TempDir()
	file := filepath.Join(dir, "db")
	must(t, os.WriteFile(file, []byte("old"), 0o600))
	want(t, l.Restore(t.Context(), s, file), ErrDamaged)
	got, err := os.ReadFile(file)
	must(t, err)
	if left, _ := os.ReadDir(dir); len(left) != 1 || string(got) != "old" {
		t.Error("failed restore changed the file or left a temporary file")
	}
}
