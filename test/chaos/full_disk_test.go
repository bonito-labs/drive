//go:build unix

package chaos

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// TestServerStartsOnAFullDisk needs -chaos.disk, as it fills one.
func TestServerStartsOnAFullDisk(t *testing.T) {
	if !*fullDisk {
		t.Skip("needs -chaos.disk")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	p, err := NewProcess(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	full := false
	defer func() {
		if full {
			p.empty()
		}
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	}()
	d, err := p.owner.Open(ctx, p.drive)
	if err != nil {
		t.Fatal(err)
	}
	put := func(name string) (api.Entry, error) {
		done, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: name, Content: &api.Content{Size: 5, Inline: []byte("hello")}}}})
		if err != nil {
			return api.Entry{}, err
		}
		return done.Results[0].Entry, nil
	}
	e, err := put("a.txt")
	if err != nil {
		t.Fatal(err)
	}
	reserve := filepath.Join(p.volume, "data", "reserve")
	for {
		if files, _ := os.ReadDir(reserve); len(files) == 4 {
			break
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			t.Fatal("no reserve")
		}
	}
	if err := p.fill(); err != nil {
		t.Fatal(err)
	}
	full = true
	for _, stop := range []func() error{p.server.Kill, p.server.Stop} {
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		if err := p.server.Restart(ctx); err != nil {
			t.Fatal("no start on a full disk:", err)
		}
		if _, err := d.Stat(ctx, "a.txt"); err != nil {
			t.Fatal("nothing can be read:", err)
		}
		if page, err := d.Grep(ctx, api.GrepOptions{Pattern: "hello"}); err != nil || len(page.Matches) != 1 {
			t.Fatal("nothing can be searched:", page, err)
		}
	}
	if _, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpDelete, ID: e.ID, Base: e.Rev}}}); err != nil {
		t.Fatal("nothing can be deleted:", err)
	}
	if err := p.empty(); err != nil {
		t.Fatal(err)
	}
	full = false
	for {
		if _, err := put("b.txt"); err == nil {
			break
		} else if api.CodeOf(err) != api.CodeFull {
			t.Fatal(err)
		}
		select {
		case <-time.After(200 * time.Millisecond):
		case <-ctx.Done():
			t.Fatal("still full with room again")
		}
	}
}
