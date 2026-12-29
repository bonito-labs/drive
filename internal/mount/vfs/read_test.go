package vfs

import (
	"errors"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// A kernel fills the bytes it lacks with zeros. So a program that was told the
// size of the old content reads the old content, and is asked to look again.
func TestReadGivesWhatWasLookedAt(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.save("doc", "one\n"))
	b.waitRead("doc", "one\n")
	ino, err := b.walk("doc")
	b.do(err)
	before, err := b.fs.Getattr(bg, ino)
	b.do(err)
	arrived := func(text string) {
		t.Helper()
		b.waitFor("the news", func() bool {
			b.fs.mu.Lock()
			defer b.fs.mu.Unlock()
			return b.fs.nodes[ino].Size == int64(len(text))
		})
	}

	for _, text := range []string{"one\ntwo\n", "x"} { // longer, then shorter
		a.do(a.save("doc", text))
		a.flush()
		arrived(text)
		buf := make([]byte, 100)
		n, _, err := b.fs.Read(bg, ino, buf, 0)
		if err != nil || string(buf[:n]) != "one\n" {
			t.Fatalf("read %q, %v after Getattr said %d bytes", buf[:n], err, before.Size)
		}
		if _, err := b.fs.ReadAttr(bg, ino); !errors.Is(err, syscall.EAGAIN) {
			t.Fatalf("attributes of the new content with the old bytes: %v", err)
		}
	}
	// What macOS puts back after it wrote extended attributes is no news.
	time.Sleep(2 * readTime)
	b.do2(b.fs.Setattr(bg, ino, fsys.SetAttr{ModTime: &before.ModTime}))
	if now, err := b.fs.Getattr(bg, ino); err != nil || now.Size != 1 || now.ModTime.Equal(before.ModTime) {
		t.Fatalf("%+v, %v: other content with the time of the old", now, err)
	}
	if got, err := b.readIno(ino); got != "x" {
		t.Fatalf("read %q, %v", got, err)
	}

	// An edit of the content that was read is made from that revision.
	a.do(a.save("doc", "y y"))
	a.flush()
	arrived("y y")
	if got, _ := b.readIno(ino); got != "x" {
		t.Fatalf("read %q", got)
	}
	b.do(b.save("doc", "x and mine"))
	b.flush()
	if got := server(t, m); len(got) != 2 {
		t.Errorf("no copy although the edit was made without knowing the other: %q", got)
	}
}

// The kernel puts a size that it hears of over the bytes that arrive after it.
func TestNoNewSizeWhileOldBytesAreOnTheirWay(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.save("doc", "one\n"))
	b.waitRead("doc", "one\n")
	ino, err := b.walk("doc")
	b.do(err)
	size := func() uint64 {
		t.Helper()
		got, err := b.fs.Getattr(bg, ino)
		b.do(err)
		return uint64(got.Size)
	}
	look := func(n int) (shown int64, late bool) { // n more reads that are not answered
		b.fs.mu.Lock()
		defer b.fs.mu.Unlock()
		b.fs.nodes[ino].readers += n
		return b.fs.nodes[ino].Size, b.fs.late[ino] != nil
	}
	change := func(text string) {
		t.Helper()
		a.do(a.save("doc", text))
		a.flush()
	}

	time.Sleep(2 * readTime)
	look(1)
	change("one\ntwo\n")
	b.waitFor("the news", func() bool { _, late := look(0); return late })
	time.Sleep(3 * maxReadTime)
	if shown, _ := look(0); shown != 4 || size() != 4 {
		t.Fatalf("%d bytes shown in the middle of a read", shown)
	}
	b.fs.answer(b.fs.nodes[ino])
	b.waitFor("the new size", func() bool { return size() == 8 })

	// Read after the news, by a program that looked before.
	time.Sleep(2 * readTime)
	change("one\ntwo\nthree\n")
	b.waitFor("the news", func() bool { shown, _ := look(0); return shown == 14 })
	look(1)
	if got := size(); got != 8 {
		t.Fatalf("%d bytes while the old ones are read", got)
	}
	b.fs.answer(b.fs.nodes[ino])
	b.waitFor("the new size", func() bool { return size() == 14 })
}

func (r *rig) do2(_ fsys.Attr, err error) {
	r.t.Helper()
	r.do(err)
}

// A save that the server merged leaves other bytes in the file than the ones
// a program may be reading at that moment.
func TestNoMergedSizeWhileTheEditIsRead(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.save("doc.txt", "one\ntwo\nthree\n"))
	b.waitRead("doc.txt", "one\ntwo\nthree\n")
	ino, err := b.walk("doc.txt")
	b.do(err)
	const mine, merged = "one\ntwo\nthree\nmine\n", "ada\none\ntwo\nthree\nmine\n"
	b.drive.partition(true)
	b.do(b.save("doc.txt", mine))
	b.fs.mu.Lock()
	n := b.fs.nodes[ino]
	n.readers++ // a read that is not answered
	b.fs.mu.Unlock()
	a.do(a.save("doc.txt", "ada\none\ntwo\nthree\n"))
	a.flush()
	b.drive.partition(false)
	b.flush()
	b.waitFor("the merge", func() bool {
		b.fs.mu.Lock()
		defer b.fs.mu.Unlock()
		return n.Size == int64(len(merged)) && !n.Dirty
	})

	if a, err := b.fs.ReadAttr(bg, ino); !errors.Is(err, syscall.EAGAIN) {
		t.Errorf("%d bytes, %v with the bytes of the edit", a.Size, err)
	}
	if a, err := b.fs.Getattr(bg, ino); err != nil || a.Size != int64(len(mine)) {
		t.Errorf("%d bytes, %v while the edit is read", a.Size, err)
	}
	if got, err := b.readIno(ino); got != mine {
		t.Errorf("read %q, %v after a look at the edit", got, err)
	}
	b.fs.answer(n)
	time.Sleep(2 * readTime)
	if a, err := b.fs.Getattr(bg, ino); err != nil || a.Size != int64(len(merged)) {
		t.Errorf("%d bytes, %v after the read", a.Size, err)
	}
	if got, err := b.readIno(ino); got != merged {
		t.Errorf("read %q, %v after the read", got, err)
	}
}

// The system renames a file that is replaced or deleted while a program has it
// open. News that waited for the program must not empty it then.
func TestNewsForAFileThatWasReplaced(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.save("doc", "one\n"))
	b.waitRead("doc", "one\n")
	ino, err := b.walk("doc")
	b.do(err)
	b.fs.mu.Lock()
	n := b.fs.nodes[ino]
	n.readers++ // a read that is not answered
	b.fs.mu.Unlock()
	a.do(a.save("doc", "one\ntwo\n"))
	a.flush()
	b.waitFor("the news", func() bool {
		b.fs.mu.Lock()
		defer b.fs.mu.Unlock()
		return b.fs.late[ino] != nil
	})

	n.io.RLock() // another read
	b.do(b.move("doc", ".nfs.1.1"))
	time.Sleep(maxReadTime)
	b.fs.answer(n)
	time.Sleep(4 * readTime)
	n.io.RUnlock()
	if got, err := b.readIno(ino); got != "one\n" {
		t.Fatalf("read %q, %v from the open file", got, err)
	}
}
