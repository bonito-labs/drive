package mount

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

// shaky is a drive that can lose the answer to a commit, and that does not say
// who asks the first times.
type shaky struct {
	api.Drive
	me     api.Me
	silent atomic.Int64
	deaf   atomic.Bool
	cut    atomic.Bool
	took   atomic.Bool
}

func (d *shaky) Me(context.Context) (api.Me, error) {
	if d.silent.Add(-1) >= 0 {
		return api.Me{}, api.Errorf(api.CodeUnavailable, "down")
	}
	return d.me, nil
}

func (d *shaky) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if !d.deaf.Load() {
		return d.Drive.Commit(ctx, req)
	}
	d.cut.Store(true) // or the feed would tell what the answer does not
	_, err := d.Drive.Commit(ctx, req)
	if err == nil {
		d.took.Store(true)
		err = api.Errorf(api.CodeUnavailable, "down")
	}
	return api.CommitResult{}, err
}

func (d *shaky) Changes(ctx context.Context, after int64, limit int) (api.ChangePage, error) {
	if d.cut.Load() {
		return api.ChangePage{}, api.Errorf(api.CodeUnavailable, "down")
	}
	return d.Drive.Changes(ctx, after, limit)
}

// A drive can answer even when the first account lookup failed. Retry before
// deciding whether a save came from this mount. With no answer, keep both.
func TestAccountAfterFailedLookup(t *testing.T) {
	for _, c := range []struct {
		name   string
		silent int64
		files  int
	}{{"known", 0, 1}, {"known the second time", 1, 1}, {"never known", 1 << 40, 2}} {
		t.Run(c.name, func(t *testing.T) {
			ctx := t.Context()
			do := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			by := api.Actor{User: "usr_ada", Name: "ada", Label: "laptop", Kind: api.DeviceToken}
			m := apitest.NewMem("team")
			drive := &shaky{Drive: m.Open(apitest.Grant{Actor: by}), me: api.Me{User: api.User{ID: by.User}, Token: api.TokenInfo{Label: by.Label, Kind: by.Kind}}}
			dir := filepath.Join(t.TempDir(), "files")
			var online atomic.Bool
			online.Store(true)
			open := func() *vfs.FS {
				t.Helper()
				l := &line{connect: func(context.Context) (api.Drive, error) {
					if !online.Load() {
						return nil, api.Errorf(api.CodeUnavailable, "down")
					}
					return drive, nil
				}}
				fs, err := vfs.Open(ctx, vfs.Options{Drive: l, Own: l.own, Dir: dir})
				do(err)
				t.Cleanup(func() { fs.Close() })
				return fs
			}
			drive.deaf.Store(true)
			fs := open()
			file, err := fs.Create(ctx, fsys.Root, "new.txt", 0o644, false)
			do(err)
			do(fs.Write(ctx, file.Ino, []byte("first\n"), 0))
			do(fs.Sync(ctx, file.Ino))
			for end := time.Now().Add(10 * time.Second); !drive.took.Load(); time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the first save did not go out")
				}
			}
			do(fs.Close())

			online.Store(false)
			drive.deaf.Store(false)
			drive.cut.Store(false)
			drive.silent.Store(c.silent)
			fs = open()
			file, err = fs.Lookup(ctx, fsys.Root, "new.txt")
			do(err)
			do(fs.Write(ctx, file.Ino, []byte("second\n"), 6))
			do(fs.Sync(ctx, file.Ino))
			online.Store(true)
			wait, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			if left := fs.Flush(wait); left != 0 {
				t.Fatalf("%d changes left: %+v", left, fs.Status())
			}

			page, err := drive.List(ctx, api.ListOptions{Recursive: true})
			do(err)
			var got []string
			for _, e := range page.Entries {
				data, err := apitest.ReadAll(ctx, drive, e.ID, e.Rev)
				do(err)
				got = append(got, fmt.Sprintf("%s: %q", e.Path, data))
			}
			if len(got) != c.files || !slices.ContainsFunc(got, func(s string) bool { return strings.HasSuffix(s, `: "first\nsecond\n"`) }) {
				t.Errorf("%d files, want %d with the second save in one: %s", len(got), c.files, got)
			}
		})
	}
}

func TestOwnSaveNeedsTheSameTokenKind(t *testing.T) {
	l := &line{me: api.Me{User: api.User{ID: "usr_ada"}, Token: api.TokenInfo{Label: "laptop", Kind: api.DeviceToken}}}
	for _, by := range []api.Actor{
		{User: "usr_ada", Label: "laptop", Kind: api.SandboxToken},
		{User: "usr_bob", Label: "laptop", Kind: api.DeviceToken},
		{User: "usr_ada", Label: "desktop", Kind: api.DeviceToken},
	} {
		if l.own(by) {
			t.Errorf("claimed a save from %+v", by)
		}
	}
}
