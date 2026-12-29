package cli

import (
	"context"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

// The mount can finish its initial listing but cannot send a save.
type unsentMount struct{ api.Drive }

func (unsentMount) Commit(context.Context, api.CommitRequest) (api.CommitResult, error) {
	return api.CommitResult{}, api.Errorf(api.CodeUnavailable, "offline")
}

func TestMountRecoveredSaveSession(t *testing.T) {
	for _, tc := range []struct {
		name, writer, next    string
		both, appendToPending bool
	}{
		{"different session", "A", "B", false, false},
		{"two sessions pending", "A", "B", true, false},
		{"one unsent edit by both sessions", "A", "B", false, true},
		{"same session", "A", "A", false, false},
		{"legacy journal without session", "", "B", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			d := newDesk(t)
			if tc.both {
				d.at("team", "original.txt", "unchanged")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			info, err := d.drive.Info(ctx)
			must(err)
			token, err := d.owner.CreateToken(ctx, api.TokenRequest{
				Label: "writer", Kind: api.AgentToken, Grants: []api.Grant{{Drive: info.ID, Write: true}},
			})
			must(err)
			agent := &desk{vars: map[string]string{
				"BONITO_HOME": t.TempDir(), "BONITO_URL": d.url, "BONITO_TOKEN": token.Secret,
			}}
			dir := t.TempDir()
			open := func(session string, offline bool) *vfs.FS {
				t.Helper()
				r := mountRecord{DriveID: info.ID, Token: tokenSum(token.Secret), Session: session}
				drive, err := connectMount(Env{Getenv: agent.getenv}, r)(ctx)
				must(err)
				if offline {
					drive = unsentMount{drive}
				}
				fs, err := vfs.Open(ctx, vfs.Options{Drive: drive, Dir: dir, Session: r.Session})
				must(err)
				return fs
			}
			save := func(fs *vfs.FS, name string) {
				t.Helper()
				a, err := fs.Create(ctx, fsys.Root, name, 0o644, true)
				must(err)
				must(fs.Write(ctx, a.Ino, []byte(name), 0))
				must(fs.Sync(ctx, a.Ino))
			}
			queue := func(session, name string, want int) {
				t.Helper()
				fs := open(session, true)
				defer func() { must(fs.Close()) }()
				save(fs, name)
				if tc.both {
					// A renames a file. B saves over it by replacing it.
					if session == tc.writer {
						must(fs.Rename(ctx, fsys.Root, "original.txt", fsys.Root, "moved.txt", true))
					} else {
						save(fs, "edit.tmp")
						must(fs.Rename(ctx, fsys.Root, "edit.tmp", fsys.Root, "moved.txt", false))
					}
					want++
				}
				if got := fs.Status().Unsent; got != want {
					t.Fatalf("unsent before restart = %d, want %d", got, want)
				}
				if _, err := d.drive.Stat(ctx, name); api.CodeOf(err) != api.CodeNotFound {
					t.Fatalf("%s before restart: got %v, want not found", name, err)
				}
			}
			queue(tc.writer, "pending.txt", 1)
			if tc.both {
				queue(tc.next, "second.txt", 2)
			}

			text, author := "pending.txt", tc.writer
			if tc.appendToPending {
				fs := open(tc.next, true)
				a, err := fs.Lookup(ctx, fsys.Root, "pending.txt")
				must(err)
				must(fs.Write(ctx, a.Ino, []byte("+"), a.Size))
				must(fs.Sync(ctx, a.Ino))
				must(fs.Close())
				text, author = text+"+", ""
			}

			fs := open(tc.next, false)
			defer fs.Close()
			check := func(name, content, want string) {
				t.Helper()
				if left := fs.Flush(ctx); left != 0 {
					t.Fatalf("%d unsent changes after restart", left)
				}
				e, err := d.drive.Stat(ctx, name)
				must(err)
				if e.CID != api.HashBlock([]byte(content)) || e.Actor.Label != token.Info.Label {
					t.Fatalf("%s: unexpected content or token label: %+v", name, e)
				}
				commit, err := d.drive.CommitAt(ctx, e.Rev)
				must(err)
				if e.Actor.Session != want || commit.Actor.Session != want {
					t.Errorf("%s entry session = %q, commit %d session = %q, want %q", name, e.Actor.Session, e.Rev, commit.Actor.Session, want)
				}
			}
			check("pending.txt", text, author)
			files := []string{"fresh.txt"}
			if tc.both {
				check("second.txt", "second.txt", tc.next)
				check("moved.txt", "edit.tmp", tc.next)
				files = append(files, "second.txt")
			}
			save(fs, "fresh.txt")
			check("fresh.txt", "fresh.txt", tc.next)
			if tc.writer != tc.next {
				d.ok("undo", "--drive", info.ID, "--session", tc.next, "--yes")
				if tc.both {
					d.reads(info.ID, "moved.txt", "unchanged")
				}
				for _, name := range files {
					if _, err := d.drive.Stat(ctx, name); api.CodeOf(err) != api.CodeNotFound {
						t.Errorf("after undo %s: got %v for %s, want not found", tc.next, err, name)
					}
				}
				if e, err := d.drive.Stat(ctx, "pending.txt"); err != nil || e.CID != api.HashBlock([]byte(text)) {
					t.Errorf("undo %s should leave pending.txt intact: %v", tc.next, err)
				}
			}
		})
	}
}
