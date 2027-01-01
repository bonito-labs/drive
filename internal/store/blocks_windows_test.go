package store

import (
	"bytes"
	"io"
	"sync"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/remote"
	"golang.org/x/sys/windows"
)

// As the last local copy leaves, a reader must get either the file it
// opened before removal or the copy already in the bucket.
func TestDiskReadDuringBucketMove(t *testing.T) {
	front := newFrontS3(t, remote.NewMemory())
	data := noise(api.MaxInline + 1)
	hash := api.HashBlock(data)
	check(t, front.Put(bg, hash, data))
	b, err := OpenBucket(front.address, func(string) string { return "key" })
	check(t, err)
	defer b.http.CloseIdleConnections()
	d, err := NewDisk(t.TempDir())
	check(t, err)
	d.next.Store(b)

	for range 64 {
		check(t, d.replace(hash, data))
		start := make(chan struct{})
		var readers sync.WaitGroup
		for range 3 {
			readers.Go(func() {
				<-start
				r, err := d.Get(bg, hash, 5, 100)
				if err != nil {
					t.Error(err)
					return
				}
				defer r.Close()
				got, err := io.ReadAll(r)
				if err != nil || !bytes.Equal(got, data[5:105]) {
					t.Errorf("read %d bytes during move: %v", len(got), err)
				}
			})
		}
		close(start)
		err := d.unlink(hash)
		readers.Wait()
		if sharingViolation(err) {
			// An open reader held the file. The mover tries again later.
			err = d.unlink(hash)
		}
		check(t, err)
	}

	// A genuine sharing violation must still reach the caller.
	check(t, d.replace(hash, data))
	name, err := windows.UTF16PtrFromString(d.file(hash))
	check(t, err)
	h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	check(t, err)
	defer windows.CloseHandle(h)
	r, err := d.Get(bg, hash, 5, 100)
	if r != nil {
		r.Close()
	}
	if !sharingViolation(err) {
		t.Fatalf("read a locked file: %v", err)
	}
}
