package vfs

import (
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
)

func TestFailedReadBeforeRestartAfterMerge(t *testing.T) {
	t.Parallel()
	const orig = "1\n2\n3\n4\n5\n"
	const merged = "bob\n2\n3\n4\nada\n"
	const theirs = "1\n2\n3\n4\nada\n"
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.save("log.txt", orig))
	a.flush()
	b.waitRead("log.txt", orig)
	b.drive.partition(true)
	b.do(b.save("log.txt", "bob\n2\n3\n4\n5\n"))
	a.do(a.save("log.txt", theirs))
	a.flush()
	b.drive.partition(false)
	b.flush()
	equal(t, "merged", server(t, m), map[string]string{"log.txt": merged})
	b.waitFor("size of the merged text", func() bool {
		ino, err := b.walk("log.txt")
		b.do(err)
		attr, err := b.fs.Getattr(bg, ino)
		b.do(err)
		return attr.Size == int64(len(merged))
	})
	b.drive.partition(true)
	if data, err := b.read("log.txt"); err == nil || len(data) != 0 {
		t.Fatalf("offline read of uncached merge: %q, %v", data, err)
	}
	b.do(b.fs.journal.flush(false))
	b.crash()
	b.open()
	b.do(b.save("log.txt", orig))
	b.drive.partition(false)
	b.flush()
	equal(t, "server", server(t, m), map[string]string{"log.txt": theirs})
}
