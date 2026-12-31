package search_test

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/bonito-labs/drive/internal/search"
)

func segmentFiles(t testing.TB, dir string) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.seg"))
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func write(t testing.TB, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// damage truncates, changes or deletes some of the segments.
func damage(t testing.TB, r *rand.Rand, dir string) {
	t.Helper()
	for _, name := range segmentFiles(t, dir) {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		switch r.IntN(8) {
		case 0:
			write(t, name, data[:r.IntN(len(data))])
		case 1:
			for range 1 + r.IntN(3) {
				data[r.IntN(len(data))] ^= byte(1 + r.IntN(255))
			}
			write(t, name, data)
		case 2:
			os.Remove(name)
		}
	}
}

func TestEveryDamageIsDropped(t *testing.T) {
	dir := t.TempDir()
	x := openSmall(t, dir, search.Limits{})
	src := newFiles("alpha beta", "beta gamma\x00", "gamma delta")
	addAll(t, x, src)
	x.Close()
	names := segmentFiles(t, dir)
	if len(names) != 1 {
		t.Fatalf("segments %v", names)
	}
	good, err := os.ReadFile(names[0])
	if err != nil {
		t.Fatal(err)
	}
	check := func(what string, at int, data []byte) {
		write(t, names[0], data)
		x := openSmall(t, dir, search.Limits{})
		defer x.Close()
		if s := x.Stats(); s.Docs != 0 || s.Segments != 0 {
			t.Fatalf("%s at %d was believed: %+v", what, at, s)
		}
		if left := segmentFiles(t, dir); len(left) != 0 {
			t.Fatalf("%s at %d was kept", what, at)
		}
	}
	for at := range good {
		data := append([]byte(nil), good...)
		data[at] ^= 0x10
		check("a changed byte", at, data)
	}
	for n := 0; n < len(good); n += 7 {
		check("a cut", n, good[:n])
	}
	write(t, names[0], good)
	again := openSmall(t, dir, search.Limits{})
	defer again.Close()
	if s := again.Stats(); s.Docs != 3 || s.Segments != 1 {
		t.Fatalf("an intact segment was not loaded: %+v", s)
	}
}

func TestOpenKeepsToItsOwnFiles(t *testing.T) {
	dir := t.TempDir()
	mine := filepath.Join(dir, "notes.txt")
	half := filepath.Join(dir, "0000000000000007.seg.tmp")
	foreign := filepath.Join(dir, "0000000000000008.seg")
	for _, path := range []string{mine, half, foreign} {
		write(t, path, []byte("something else entirely, long enough to read"))
	}
	x := openSmall(t, dir, search.Limits{})
	x.Wait()
	x.Close()
	if _, err := os.Stat(mine); err != nil {
		t.Error("a file of someone else was removed")
	}
	for _, path := range []string{half, foreign} {
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s is still there", path)
		}
	}
	if _, err := search.Open(mine); err == nil {
		t.Error("a file was opened as a folder")
	}
}
