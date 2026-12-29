package search_test

import (
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/server"
)

// TestScaleServer measures search through a real server's store.
func TestScaleServer(t *testing.T) {
	if os.Getenv("BONITO_SCALE") == "" {
		t.Skip("set BONITO_SCALE=1")
	}
	srv, err := server.New(server.Config{Data: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	made, err := srv.Store.Setup(t.Context(), "Ada", "test")
	if err != nil {
		t.Fatal(err)
	}
	account, err := srv.Account(made.Secret)
	if err != nil {
		t.Fatal(err)
	}
	info, err := account.CreateDrive(t.Context(), "scale")
	if err != nil {
		t.Fatal(err)
	}
	d, err := account.Open(t.Context(), info.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewPCG(1, 1))
	c := newCorpus()
	start := time.Now()
	const count = 100_000
	for n := 0; n < count; {
		var ops []api.Op
		for range 500 {
			var b strings.Builder
			for size := 500 + r.IntN(4000); b.Len() < size; {
				c.code(&b)
			}
			text := b.String()
			ops = append(ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("d%02d/s%02d/f%06d.txt", n%50, n/50%40, n), Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}})
			n++
		}
		if _, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: ops}); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%d files in %v", count, time.Since(start).Round(time.Millisecond))
	for _, opt := range []api.GrepOptions{
		{Pattern: "x", Glob: "*.none"}, {Pattern: "x", Glob: "*.none"}, {Pattern: "zq no such thing"}, {Pattern: "zq no such thing"}, {Pattern: "return"}, {},
		{Pattern: "zq no such thing"}, {Pattern: "zq no such thing"}, {Pattern: "zq no such thing", Folder: "d07"}, {Pattern: "return"},
	} {
		if opt.Pattern == "" {
			time.Sleep(60 * time.Second) // for the index to be built
			continue
		}
		pages := 0
		start := time.Now()
		for {
			page, err := d.Grep(t.Context(), opt)
			if err != nil {
				t.Fatal(err)
			}
			if pages++; page.Complete || len(page.Matches) >= 100 {
				break
			}
			opt.Cursor = page.Cursor
		}
		t.Logf("%q %s%s: %v, %d pages", opt.Pattern, opt.Glob, opt.Folder, time.Since(start).Round(time.Millisecond), pages)
	}
}
