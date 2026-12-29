package vfs

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// batching counts requests for many blocks.
type batching struct {
	*flaky
	many, sent atomic.Int64
	broken     atomic.Bool
}

func (d *batching) ReadBlocks(ctx context.Context, hashes []string) ([][]byte, error) {
	d.many.Add(1)
	if d.broken.Load() {
		return nil, errDown
	}
	got, err := api.ReadBlocks(ctx, d.Drive, hashes)
	for _, data := range got {
		d.sent.Add(int64(len(data)))
	}
	return got, err
}

// forest fills a drive with files in folders of folders and mounts it.
func forest(t *testing.T, count int) (*rig, *batching, []string) {
	m := apitest.NewMem("test")
	d := m.Open(apitest.Grant{Actor: actor("ada")})
	var ops []api.Op
	var paths []string
	for i := range count {
		path := fmt.Sprintf("d%d/e%d/f%04d.txt", i%3, i%5, i)
		if i%7 == 0 {
			path = fmt.Sprintf("d%d/f%04d.txt", i%3, i)
		}
		data := []byte("text of " + path)
		ops = append(ops, api.Op{Kind: api.OpPut, Path: path, Content: &api.Content{Size: int64(len(data)), Inline: data}})
		paths = append(paths, path)
	}
	if _, err := d.Commit(bg, api.CommitRequest{Key: "forest", Ops: ops}); err != nil {
		t.Fatal(err)
	}
	r := newRig(t, m, "bob")
	r.fs.Close()
	b := &batching{flaky: r.drive}
	fs, err := Open(bg, Options{Drive: b, Dir: r.dir, Cache: 64 << 20})
	if err != nil {
		t.Fatal(err)
	}
	r.fs = fs
	return r, b, paths
}

// search reads all files the way grep -r does.
func (r *rig) search(dir fsys.Ino, prefix string, each func(path, text string)) {
	list, _, err := r.fs.Readdir(bg, dir, 0, 1<<20)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, e := range list {
		if e.Attr.Type == fsys.Folder {
			r.search(e.Attr.Ino, prefix+e.Name+"/", each)
			continue
		}
		text, err := r.readIno(e.Attr.Ino)
		if err != nil {
			r.t.Fatal(err)
		}
		each(prefix+e.Name, text)
	}
}

func TestSearchGetsManyFilesAtOnce(t *testing.T) {
	r, d, paths := forest(t, 1000)
	seen := 0
	r.search(fsys.Root, "", func(path, text string) {
		if seen++; text != "text of "+path {
			t.Fatalf("%s has %q", path, text)
		}
	})
	if seen != len(paths) {
		t.Errorf("read %d of %d files", seen, len(paths))
	}
	if alone, many := d.reads.Load(), d.many.Load(); alone+many > 40 {
		t.Errorf("%d requests for one file and %d for many", alone, many)
	}
}

func TestSearchWithoutBatches(t *testing.T) {
	r, d, _ := forest(t, 200)
	d.broken.Store(true)
	r.search(fsys.Root, "", func(path, text string) {
		if text != "text of "+path {
			t.Fatalf("%s has %q", path, text)
		}
	})
	if d.many.Load() == 0 || d.many.Load() > 4 {
		t.Errorf("%d requests for many files that all fail", d.many.Load())
	}
}

func TestFewReadsGetNothingElse(t *testing.T) {
	r, d, paths := forest(t, 200)
	for _, path := range paths[:2] {
		if _, err := r.read(path); err != nil {
			t.Fatal(err)
		}
	}
	if d.reads.Load() != 2 || d.many.Load() != 0 {
		t.Errorf("%d and %d requests for two files", d.reads.Load(), d.many.Load())
	}
}

// shelf has blocks at hand, which Mem looks for.
type shelf struct {
	api.Drive
	blocks map[string][]byte
	away   time.Duration

	alone, many atomic.Int64
}

func (s *shelf) ReadBlocks(_ context.Context, hashes []string) ([][]byte, error) {
	s.many.Add(1)
	time.Sleep(s.away)
	var out [][]byte
	for _, hash := range hashes {
		out = append(out, s.blocks[hash])
	}
	return out, nil
}

func (s *shelf) ReadBlock(_ context.Context, hash string, _, _ int64) (io.ReadCloser, error) {
	time.Sleep(s.away)
	s.alone.Add(1)
	return io.NopCloser(bytes.NewReader(s.blocks[hash])), nil
}

func BenchmarkSearch(b *testing.B) {
	d := &shelf{Drive: apitest.NewMem("test").Open(apitest.Grant{Actor: actor("ada")}), blocks: map[string][]byte{}}
	const count = 20000
	pad := strings.Repeat("some words of text ", 180)
	for i := 0; i < count; i += 1000 {
		var ops []api.Op
		for j := range 1000 {
			data := []byte(fmt.Sprint(i+j) + pad)
			ops = append(ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("d%d/f%05d.txt", (i+j)%20, i+j), Content: &api.Content{Size: int64(len(data)), Inline: data}})
			d.blocks[api.HashBlock(data)] = data
		}
		if _, err := d.Commit(bg, api.CommitRequest{Key: fmt.Sprint(i), Ops: ops}); err != nil {
			b.Fatal(err)
		}
	}
	for _, how := range []string{"cold", "far", "warm"} {
		b.Run(how, func(b *testing.B) {
			r := &rig{t: b}
			if d.away = 0; how == "far" {
				d.away = 20 * time.Millisecond
			}
			for b.Loop() {
				if how != "warm" || r.fs == nil {
					b.StopTimer()
					if r.fs != nil {
						r.fs.Close()
					}
					fs, err := Open(bg, Options{Drive: d, Dir: b.TempDir()})
					if err != nil {
						b.Fatal(err)
					}
					r.fs = fs
					if how == "warm" {
						r.search(fsys.Root, "", func(string, string) {})
					}
					b.StartTimer()
				}
				r.search(fsys.Root, "", func(string, string) {})
			}
			r.fs.Close()
			b.ReportMetric(float64(count*b.N)/b.Elapsed().Seconds(), "files/s")
			b.ReportMetric(float64(d.alone.Swap(0)+d.many.Swap(0))/float64(b.N), "requests/op")
		})
	}
}
