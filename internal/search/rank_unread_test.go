package search_test

import (
	"encoding/binary"
	"hash/crc32"
	"os"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/search"
)

func TestUnreadFollowsTheNameOfEachCopy(t *testing.T) {
	const latin1 = "caf\xe9"
	for _, names := range [][2]string{{"a.bin", "b.txt"}, {"a.txt", "b.BIN"}} {
		t.Run(names[0], func(t *testing.T) {
			d, src := drive(t, names[0], latin1)
			dir := t.TempDir()
			x := openSmall(t, dir, search.Limits{})
			addAll(t, x, src)
			x.Close()

			put(t, d, names[1], latin1)
			x = openSmall(t, dir, search.Limits{})
			opt := api.SearchOptions{Query: "missing"}
			plain := ranked(t, nil, src, opt)
			got := ranked(t, x, src, opt)
			if plain.Unread != 1 || !sameAnswer(got, plain) {
				t.Fatalf("unread after reopening = %d, without index = %d, want 1", got.Unread, plain.Unread)
			}
		})
	}
}

func TestVersionFiveWordPostingsRebuilt(t *testing.T) {
	_, src := drive(t, "number.txt", "3.14")
	dir := t.TempDir()
	x := openSmall(t, dir, search.Limits{})
	addAll(t, x, src)
	x.Close()
	name := segmentFiles(t, dir)[0]
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint32(data[8:], 5)
	end := len(data) - 4
	binary.LittleEndian.PutUint32(data[end:], crc32.Checksum(data[:end], crc32.MakeTable(crc32.Castagnoli)))
	write(t, name, data)
	x = openSmall(t, dir, search.Limits{})
	counted := &countingSource{Source: src}
	ranked(t, x, counted, api.SearchOptions{Query: "missing"})
	if n := counted.reads.Load(); n != 1 {
		t.Fatalf("got %d reads, want old word postings rebuilt", n)
	}
}

// A v4 segment could remember a .bin file as binary even when it held Latin-1.
// Old word postings need rebuilding, but known unread entries still save reads.
func TestUnreadAfterIndexUpgrade(t *testing.T) {
	const latin1 = "caf\xe9"
	const other = "cr\xe8me"
	_, src := drive(t, "a.bin", latin1, "b.txt", "ordinary text", "c.bin", other)
	dir := t.TempDir()
	x := openSmall(t, dir, search.Limits{})
	addAll(t, x, src)
	x.Close()

	name := segmentFiles(t, dir)[0]
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint32(data[8:], 4)
	data[16+32] = 0 // first file's state, after the header and content ID
	end := len(data) - 4
	binary.LittleEndian.PutUint32(data[end:], crc32.Checksum(data[:end], crc32.MakeTable(crc32.Castagnoli)))
	write(t, name, data)

	x = openSmall(t, dir, search.Limits{WarmFiles: 10, WarmBytes: 1024})
	_, renamed := drive(t, "a.txt", latin1, "b.txt", "ordinary text", "c.bin", other)
	counted := &countingSource{Source: renamed}
	page := ranked(t, x, counted, api.SearchOptions{Query: "missing"})
	if n := counted.reads.Load(); page.Unread != 1 || n != 2 {
		t.Errorf("got %d unread and %d reads, want 1 unread and 2 reads", page.Unread, n)
	}
}
