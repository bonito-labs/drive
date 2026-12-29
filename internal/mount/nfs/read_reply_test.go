package nfs

import (
	"bytes"
	"context"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// The bytes are already read. Hold only the attribute lookup until the test
// has observed the current version through an independent lookup and read.
type replyFile struct {
	*memFS
	waiting, resume chan struct{}
	unavailable     bool
}

func (f *replyFile) ReadAttr(ctx context.Context, ino fsys.Ino) (fsys.Attr, error) {
	close(f.waiting)
	<-f.resume
	if f.unavailable {
		return fsys.Attr{}, syscall.EAGAIN
	}
	return f.memFS.ReadAttr(ctx, ino)
}

func TestReadReplyAtEOF(t *testing.T) {
	for _, c := range []struct {
		name          string
		then, now     int
		offset, count int
		omit          bool
	}{
		{"ordinary", 49, 49, 0, 128, false},
		{"nonzero", 49, 49, 13, 128, false},
		{"exact", 49, 49, 13, 36, false},
		{"partial", 49, 49, 4, 10, false},
		{"partial shortened", 49, 9, 4, 10, true},
		{"partial now at end", 49, 14, 4, 10, true},
		{"partial still fits", 49, 15, 4, 10, false},
		{"zero-count", 49, 49, 0, 0, false},
		{"empty", 0, 0, 0, 128, false},
		{"at-end", 49, 49, 49, 128, false},
		{"past-end", 49, 49, 74, 128, false},
		{"still-past-end", 49, 53, 74, 128, false},
		{"unavailable", 49, 49, 0, 128, true},
		{"grew", 49, 74, 0, 128, true},
		{"grew-with-offset", 49, 74, 13, 36, true},
		{"grew-from-empty", 0, 74, 0, 128, true},
		{"grew-through-offset", 49, 74, 60, 128, true},
		{"shortened", 74, 49, 0, 128, true},
		{"shortened-before-offset", 74, 49, 60, 128, true},
		{"truncated", 49, 0, 0, 128, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			const ino fsys.Ino = 2
			ctx := t.Context()
			f := &replyFile{memFS: newMem(), waiting: make(chan struct{}), resume: make(chan struct{}), unavailable: c.name == "unavailable"}
			before := bytes.Repeat([]byte("a"), c.then)
			f.nodes[ino] = &memNode{attr: fsys.Attr{Ino: ino, Type: fsys.File, Mode: 0o644, Size: int64(c.then)}, data: bytes.Clone(before)}
			// Invoke the ordinary reply builder in memory, without starting a server.
			s := &Server{opt: Options{FS: f}}
			s.macs.New = func() any { return newMAC([]byte("unit fixture")) }
			var args, out enc
			s.handle(&args, ino)
			args.u64(uint64(c.offset))
			args.u32(uint32(c.count))
			n := nfsCall{s: s, ctx: ctx, c: &conn{}, proc: 6, d: &dec{b: args}, e: &out, tr: &trace{}}
			done := make(chan struct{})
			go func() { defer close(done); n.doRead() }()
			release := func() { close(f.resume) }
			defer func() {
				if release != nil {
					release()
				}
			}()
			select {
			case <-f.waiting:
			case <-done:
				t.Fatal("did not request the size for this read")
			case <-time.After(2 * time.Second):
				t.Fatal("did not reach the size check")
			}
			current := before
			if c.then != c.now {
				current = bytes.Repeat([]byte("b"), c.now)
				size := int64(c.now)
				if _, err := f.Setattr(ctx, ino, fsys.SetAttr{Size: &size}); err != nil {
					t.Fatal(err)
				}
				if len(current) > 0 {
					if err := f.Write(ctx, ino, current, 0); err != nil {
						t.Fatal(err)
					}
				}
			}
			fresh, err := f.Getattr(ctx, ino)
			if err != nil || fresh.Size != int64(c.now) {
				t.Fatal("fresh lookup missed the current size")
			}
			buf := make([]byte, c.now+1)
			got, end, err := f.Read(ctx, ino, buf, 0)
			if err != nil || !end || !bytes.Equal(buf[:got], current) {
				t.Fatal("fresh read missed the current bytes")
			}
			release()
			release = nil
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("read did not complete")
			}
			d := dec{b: out}
			if status := d.u32(); status != 0 {
				t.Fatalf("read failed with status %d", status)
			}
			present := d.flag()
			size := int64(-1)
			if present {
				d.fixed(20)
				size = int64(d.u64())
				d.fixed(56)
			}
			count, eof := int(d.u32()), d.flag()
			data := d.opaque(c.count)
			want := before[min(c.offset, c.then):min(c.offset+c.count, c.then)]
			wantEnd := c.count != 0 && c.offset+len(want) >= c.then
			t.Logf("extent offset=%d got=%d eof=%v present=%v size=%d fresh=%d", c.offset, count, eof, present, size, fresh.Size)
			if d.bad || len(d.b) != 0 || count != len(want) || eof != wantEnd || !bytes.Equal(data, want) {
				t.Fatal("the successful read changed")
			}
			if present == c.omit || present && size != fresh.Size {
				t.Fatal("read attributes contradict the returned bytes, or valid attributes were lost")
			}
		})
	}
}
