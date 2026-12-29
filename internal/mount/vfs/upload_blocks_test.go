package vfs

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

type countedUploads struct {
	api.Drive
	mu       sync.Mutex
	puts     map[string]int
	failOnce string
}

func (d *countedUploads) PutBlock(ctx context.Context, hash string, data []byte) error {
	d.mu.Lock()
	d.puts[hash]++
	fail := hash == d.failOnce && d.puts[hash] == 1
	d.mu.Unlock()
	if fail {
		return errDown
	}
	return d.Drive.PutBlock(ctx, hash, data)
}

func writeBlockFile(t *testing.T, d api.Drive, blocks ...[]byte) (*rig, fsys.Ino) {
	t.Helper()
	r := &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{Drive: d}}
	r.open()
	t.Cleanup(func() { r.fs.Close() })
	a, err := r.fs.Create(bg, fsys.Root, "data.bin", 0o644, true)
	r.do(err)
	for i, b := range blocks {
		r.do(r.fs.Write(bg, a.Ino, b, int64(i)*api.BlockSize))
	}
	r.do(r.fs.Sync(bg, a.Ino))
	return r, a.Ino
}

func checkBlockFile(r *rig, blocks ...[]byte) {
	r.t.Helper()
	r.flush()
	e, err := r.drive.Stat(bg, "data.bin")
	r.do(err)
	m, err := r.drive.Manifest(bg, e.ID, e.Rev)
	r.do(err)
	var want []string
	for _, b := range blocks {
		want = append(want, api.HashBlock(b))
	}
	if !slices.Equal(m.Blocks, want) {
		r.t.Fatalf("manifest %v, want %v", m.Blocks, want)
	}
}

func TestUploadDistinctBlocks(t *testing.T) {
	zero := make([]byte, api.BlockSize)
	a := bytes.Repeat([]byte("a"), api.BlockSize)
	b := bytes.Repeat([]byte("b"), api.BlockSize)
	zeroHash, aHash, bHash := api.HashBlock(zero), api.HashBlock(a), api.HashBlock(b)
	for _, tc := range []struct {
		name     string
		blocks   [][]byte
		known    []byte
		failOnce string
		puts     map[string]int
	}{
		{name: "zeros", blocks: [][]byte{zero, zero}, puts: map[string]int{zeroHash: 1}},
		{name: "nonzero", blocks: [][]byte{a, b, a}, puts: map[string]int{aHash: 1, bHash: 1}},
		{name: "unique", blocks: [][]byte{zero, a, b}, puts: map[string]int{zeroHash: 1, aHash: 1, bHash: 1}},
		{name: "known", blocks: [][]byte{b, a, b, a}, known: b, puts: map[string]int{aHash: 1}},
		// The zero block succeeds. Only a needs a second PUT after the interruption.
		{name: "retry", blocks: [][]byte{a, zero, a, a}, failOnce: aHash, puts: map[string]int{aHash: 2, zeroHash: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				drive := apitest.NewMem("team").Open(apitest.Grant{Actor: actor("ada")})
				if tc.known != nil {
					if err := drive.PutBlock(bg, api.HashBlock(tc.known), tc.known); err != nil {
						t.Fatal(err)
					}
				}
				d := &countedUploads{Drive: drive, puts: map[string]int{}, failOnce: tc.failOnce}
				r, _ := writeBlockFile(t, d, tc.blocks...)
				checkBlockFile(r, tc.blocks...)
				d.mu.Lock()
				defer d.mu.Unlock()
				if !maps.Equal(d.puts, tc.puts) {
					t.Errorf("PUTs %v, want %v", d.puts, tc.puts)
				}
			})
		})
	}
}

// Changing the first copy must not invalidate the other positions or mark the new bytes sent.
func TestRewriteRepeatedBlockDuringUpload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		drive := apitest.NewMem("team").Open(apitest.Grant{Actor: actor("ada")})
		d := &slowPut{Drive: drive, started: make(chan struct{}), goOn: make(chan struct{})}
		zero := make([]byte, api.BlockSize)
		r, ino := writeBlockFile(t, d, zero, zero, zero)
		select {
		case <-d.started:
		case <-time.After(5 * time.Second):
			close(d.goOn)
			t.Fatal("upload did not start")
		}
		err := r.fs.Write(bg, ino, []byte("b"), 0)
		close(d.goOn)
		r.do(err)
		synctest.Wait()
		r.fs.mu.Lock()
		blocks := r.fs.nodes[ino].data.blocks
		sent := [3]bool{blocks[0].sent, blocks[1].sent, blocks[2].sent}
		r.fs.mu.Unlock()
		if sent != [3]bool{false, true, true} {
			t.Errorf("sent after rewrite = %v, want [false true true]", sent)
		}
		changed := bytes.Clone(zero)
		changed[0] = 'b'
		checkBlockFile(r, changed, zero, zero)
	})
}
