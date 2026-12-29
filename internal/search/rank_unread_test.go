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

// A v4 segment could remember a .bin file as binary even when it held Latin-1.
// The rest of the segment should still save reads after an upgrade.
func TestUnreadAfterIndexUpgrade(t *testing.T) {
	const latin1 = "caf\xe9"
	_, src := drive(t, "a.bin", latin1, "b.txt", "ordinary text")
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
	_, renamed := drive(t, "a.txt", latin1, "b.txt", "ordinary text")
	counted := &countingSource{Source: renamed}
	page := ranked(t, x, counted, api.SearchOptions{Query: "missing"})
	if n := counted.reads.Load(); page.Unread != 1 || n != 1 {
		t.Errorf("got %d unread and %d reads, want one of each", page.Unread, n)
	}
}
