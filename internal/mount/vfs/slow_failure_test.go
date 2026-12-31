package vfs

import (
	"context"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// frozen fails each read of a block after a long wait, as a server does whose
// storage stopped answering.
type frozen struct {
	api.Drive
	on    atomic.Bool
	asked atomic.Int32
}

func (d *frozen) ReadBlock(ctx context.Context, hash string, off, n int64) (io.ReadCloser, error) {
	d.asked.Add(1)
	if d.on.Load() {
		time.Sleep(longFetch)
		return nil, errDown
	}
	return d.Drive.ReadBlock(ctx, hash, off, n)
}

func TestOneLongWaitForAFailedRead(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	server := &frozen{Drive: b.drive.Drive}
	b.crash()
	b.drive.Drive = server
	b.open()
	server.on.Store(true)
	a.do(a.save("film", "a film"))
	a.do(a.save("song", "a song"))
	a.flush()
	b.waitFor("the names", func() bool {
		_, film := b.walk("film")
		_, song := b.walk("song")
		return film == nil && song == nil
	})
	server.asked.Store(0)
	if _, err := b.read("film"); err == nil {
		t.Fatal("read without storage")
	}
	// Kernels ask again for a page that failed.
	start, asked := time.Now(), server.asked.Load()
	if _, err := b.read("film"); err == nil || time.Since(start) > longFetch/2 || server.asked.Load() != asked {
		t.Fatalf("the second read: %v after %s", err, time.Since(start))
	}
	server.on.Store(false)
	b.waitRead("song", "a song") // so the storage is back
	if text, err := b.read("film"); text != "a film" {
		t.Fatal("the failure outlived its reason:", text, err)
	}
}
