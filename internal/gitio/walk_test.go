package gitio

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// counted is a drive that counts the requests for content.
type counted struct {
	api.Drive
	manifests, blocks, batches int
	asked                      [][]string
	batch                      func(ctx context.Context, d api.Drive, hashes []string) ([][]byte, error)
}

func (d *counted) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	d.manifests++
	return d.Drive.Manifest(ctx, id, rev)
}

func (d *counted) ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	d.blocks++
	return d.Drive.ReadBlock(ctx, hash, offset, length)
}

func (d *counted) ReadBlocks(ctx context.Context, hashes []string) ([][]byte, error) {
	d.batches++
	d.asked = append(d.asked, hashes)
	if d.batch != nil {
		return d.batch(ctx, d.Drive, hashes)
	}
	return api.ReadBlocks(ctx, d.Drive, hashes)
}

func (d *counted) export(t *testing.T, part string) (string, Stats) {
	t.Helper()
	info, err := d.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	w := NewWriter(&out)
	stats, err := Export(t.Context(), d, w, Options{Part: part, Ref: "refs/heads/main", UpTo: info.Seq, Info: info})
	if err == nil {
		err = w.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	return out.String(), stats
}

// oldServer answers as one without the request for many blocks.
func oldServer(context.Context, api.Drive, []string) ([][]byte, error) {
	return nil, api.Errorf(api.CodeNotFound, "There is no such address.")
}

var ann = apitest.Grant{Actor: api.Actor{User: "u1", Name: "Ann", Label: "laptop"}, Owner: true}

func commit(t *testing.T, d api.Drive, ops ...api.Op) []api.OpResult {
	t.Helper()
	done, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Message: "change", Ops: ops})
	if err != nil {
		t.Fatal(err)
	}
	return done.Results
}

func put(t *testing.T, d api.Drive, path, text string) api.Op {
	t.Helper()
	content, err := api.Upload(t.Context(), d, strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	op := api.Op{Kind: api.OpPut, Path: path, Content: content}
	if e, err := d.Stat(t.Context(), path); err == nil {
		op.Base = e.Rev
	}
	return op
}

func TestExportGetsSmallFilesTogether(t *testing.T) {
	mem := apitest.NewMem("x")
	d := mem.Open(ann)
	for i := range 300 {
		commit(t, d, put(t, d, fmt.Sprintf("src/f%d.go", i%50), fmt.Sprint("version ", i)), put(t, d, fmt.Sprintf("docs/d%d", i), fmt.Sprint("doc ", i)))
	}
	for _, part := range []string{"", "src"} {
		now, old := &counted{Drive: d}, &counted{Drive: d, batch: oldServer}
		got, _ := now.export(t, part)
		want, _ := old.export(t, part)
		if got != want {
			t.Errorf("part %q: the stream is not the one that reading each file alone gives", part)
		}
		if n := now.manifests + now.blocks + now.batches; n > 3 {
			t.Errorf("part %q: %d requests for content, %d of them for many blocks", part, n, now.batches)
		}
		if old.batches > 3 {
			t.Errorf("part %q: an old server was asked %d times for many blocks", part, old.batches)
		}
	}
}

func TestExportTogetherIsTheSame(t *testing.T) {
	mem := apitest.NewMem("x")
	d := mem.Open(ann)
	bo := mem.Open(apitest.Grant{Actor: api.Actor{User: "u2", Name: "Bø", Label: "Agent", Kind: api.AgentToken}})
	commit(t, d, put(t, d, "a/empty", ""), put(t, d, "a/bin", "\x00\xff\r\n\x00"), put(t, d, "a/日本語 é.txt", "ü"), put(t, d, "same", "ü"),
		put(t, d, "limit", strings.Repeat("l", api.MaxInline)), put(t, d, "over", strings.Repeat("o", api.MaxInline+1)),
		put(t, d, "large", strings.Repeat("g", api.BlockSize+5)))
	run := put(t, bo, "a/bin", "\x00\xff\r\n\x00")
	run.Exec = true
	commit(t, bo, run)
	e := commit(t, d, put(t, d, "b/one", "1"), put(t, d, "b/two", "2"))
	commit(t, d, api.Op{Kind: api.OpMove, ID: e[0].Entry.ID, Base: e[0].Entry.Rev, To: "c/one"}, put(t, d, "c/new", "new"))
	folder, err := d.Stat(t.Context(), "b")
	if err != nil {
		t.Fatal(err)
	}
	gone := commit(t, d, api.Op{Kind: api.OpDelete, ID: folder.ID, Base: e[0].Entry.Rev + 1}, put(t, d, "z", "z"))
	commit(t, bo, api.Op{Kind: api.OpRestore, ID: gone[0].Entry.ID, Base: gone[0].Entry.Rev, To: "back"}, put(t, bo, "z", "zz"))
	commit(t, d, api.Op{Kind: api.OpPut, Path: "twice", Content: put(t, d, "twice", "first").Content}, api.Op{Kind: api.OpMove, Path: "twice", To: "0"})
	for _, part := range []string{"", "a", "back", "c"} {
		got, stats := (&counted{Drive: d}).export(t, part)
		want, before := (&counted{Drive: d, batch: oldServer}).export(t, part)
		if got != want || fmt.Sprint(stats) != fmt.Sprint(before) {
			t.Errorf("part %q: got\n%.2000s\nwant\n%.2000s", part, got, want)
		}
	}
}

// A file that left the shared folder may not be read, though another one there
// still shows the same content.
func TestExportLeavesOutWhatIsHidden(t *testing.T) {
	mem := apitest.NewMem("x")
	d := mem.Open(ann)
	left := commit(t, d, put(t, d, "sub/left", "same"), put(t, d, "sub/other", "other"))
	commit(t, d, api.Op{Kind: api.OpMove, ID: left[0].Entry.ID, Base: left[0].Entry.Rev, To: "private/left"})
	commit(t, d, put(t, d, "sub/copy", "same"))
	scoped := mem.Open(apitest.Grant{Actor: api.Actor{User: "u9", Name: "Sam"}, Prefix: "sub"})
	got, stats := (&counted{Drive: scoped}).export(t, "")
	want, _ := (&counted{Drive: scoped, batch: oldServer}).export(t, "")
	if got != want || len(stats.Unreadable) != 1 || !strings.HasPrefix(stats.Unreadable[0], "sub/left ") {
		t.Errorf("left out %q, and the stream is\n%s\nwant\n%s", stats.Unreadable, got, want)
	}
}

func TestExportHoldsLittle(t *testing.T) {
	mem := apitest.NewMem("x")
	d := mem.Open(ann)
	size := map[string]int{}
	for i := range 3 {
		var ops []api.Op
		for j := range 40 {
			text := fmt.Sprintf("%d %d ", i, j) + strings.Repeat("x", api.MaxInline-10)
			size[api.HashBlock([]byte(text))] = len(text)
			ops = append(ops, put(t, d, fmt.Sprintf("f%d", 39-j), text))
		}
		commit(t, d, ops...)
	}
	c := &counted{Drive: d}
	c.export(t, "")
	asked := map[string]bool{}
	for _, hashes := range c.asked {
		total := 0
		for _, h := range hashes {
			if asked[h] {
				t.Errorf("%s was asked for twice", h)
			}
			asked[h] = true
			total += size[h]
		}
		if total > aheadBytes {
			t.Errorf("one reply has %d bytes", total)
		}
	}
	if len(asked) != 120 || c.manifests != 0 {
		t.Errorf("%d files were got together and %d alone", len(asked), c.manifests)
	}
}

func TestExportWhenBatchesFail(t *testing.T) {
	mem := apitest.NewMem("x")
	d := mem.Open(ann)
	for i := range 200 {
		commit(t, d, put(t, d, fmt.Sprint("f", i), fmt.Sprintf("%d %s", i, strings.Repeat("x", 20<<10))))
	}
	want, _ := (&counted{Drive: d, batch: oldServer}).export(t, "")
	for name, batch := range map[string]func(context.Context, api.Drive, []string) ([][]byte, error){
		"long replies are cut": func(ctx context.Context, d api.Drive, hashes []string) ([][]byte, error) {
			if len(hashes) > 12 {
				return nil, api.Errorf(api.CodeUnavailable, "cut")
			}
			return api.ReadBlocks(ctx, d, hashes)
		},
		"short": func(ctx context.Context, d api.Drive, hashes []string) ([][]byte, error) {
			return api.ReadBlocks(ctx, d, hashes[:min(20, len(hashes))])
		},
		"not there": func(_ context.Context, _ api.Drive, hashes []string) ([][]byte, error) {
			return make([][]byte, len(hashes)), nil
		},
		"damaged": func(_ context.Context, _ api.Drive, hashes []string) ([][]byte, error) {
			return slicesOf("bad", len(hashes)), nil
		},
	} {
		c := &counted{Drive: d, batch: batch}
		if got, _ := c.export(t, ""); got != want {
			t.Errorf("%s: the stream is another", name)
		}
		if name == "long replies are cut" && (c.manifests > 2 || c.batches > 25) {
			t.Errorf("%s: %d files read alone, %d requests for many", name, c.manifests, c.batches)
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	c := &counted{Drive: d, batch: func(ctx context.Context, _ api.Drive, _ []string) ([][]byte, error) {
		cancel()
		return nil, ctx.Err()
	}}
	info, err := d.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Export(ctx, remoteLike{c}, NewWriter(io.Discard), Options{Ref: "refs/heads/main", UpTo: info.Seq, Info: info}); !errors.Is(err, context.Canceled) || c.batches != 1 {
		t.Errorf("after a stop: %v, %d requests for many", err, c.batches)
	}
}

func slicesOf(text string, n int) [][]byte {
	out := make([][]byte, n)
	for i := range out {
		out[i] = []byte(text)
	}
	return out
}

// remoteLike refuses what is asked after the context ends, as a server's client does.
type remoteLike struct{ *counted }

func (d remoteLike) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	if ctx.Err() != nil {
		return api.Manifest{}, ctx.Err()
	}
	return d.counted.Manifest(ctx, id, rev)
}
