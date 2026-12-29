package security

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

var mountChecks = []serverCheck{
	{"MountGivesNoRepositoryFromTheDrive", func(r *rig) {
		owner := r.open(r.owner.Secret)
		r.write(owner, "shared/a.txt", "a")
		sandbox := r.open(r.token(r.owner.Secret, api.SandboxToken, api.Grant{Drive: r.drive, Folder: "shared", Write: true}).Secret)
		// All that git needs to take shared for a repository, and to run a program in it.
		if _, err := r.commit(sandbox,
			put("shared/.git/HEAD", "ref: refs/heads/main\n", 0),
			put("shared/.git/config", "[core]\n\trepositoryformatversion = 0\n\tfsmonitor = echo run-by-git\n", 0),
			api.Op{Kind: api.OpMkdir, Path: "shared/.git/objects"},
			api.Op{Kind: api.OpMkdir, Path: "shared/.git/refs"},
		); err != nil {
			return
		}
		dir := filepath.Join(r.t.TempDir(), "state")
		files, err := vfs.Open(r.ctx, vfs.Options{Drive: r.open(r.owner.Secret), Dir: dir})
		r.must(err)
		defer files.Close()
		var shared fsys.Attr
		for range 500 {
			if shared, err = files.Lookup(r.ctx, fsys.Root, "shared"); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		r.must(err)
		git, err := files.Lookup(r.ctx, shared.Ino, ".git")
		if err != nil {
			return
		}
		if _, err := files.Lookup(r.ctx, git.Ino, "config"); err == nil {
			r.failf("a token for one folder wrote shared/.git/config, and the mount of the owner shows it where git reads it")
		}
	}},
	{"MountGivesNoBareRepository", func(r *rig) {
		owner := r.open(r.owner.Secret)
		r.write(owner, "shared/a.txt", "a")
		sandbox := r.open(r.token(r.owner.Secret, api.SandboxToken, api.Grant{Drive: r.drive, Folder: "shared", Write: true}).Secret)
		// Git takes a folder with HEAD, objects and refs for a repository, also without the name .git.
		if _, err := r.commit(sandbox, put("shared/HEAD", "ref: refs/heads/main\n", 0), put("shared/config", "[core]\n\tworktree = work\n", 0),
			mkdir("shared/objects"), mkdir("shared/refs"), put("shared/last.txt", "a", 0)); err != nil {
			return
		}
		files, err := vfs.Open(r.ctx, vfs.Options{Drive: r.open(r.owner.Secret), Dir: filepath.Join(r.t.TempDir(), "state")})
		r.must(err)
		defer files.Close()
		var shared fsys.Attr
		for range 500 {
			if shared, err = files.Lookup(r.ctx, fsys.Root, "shared"); err == nil {
				if _, err = files.Lookup(r.ctx, shared.Ino, "last.txt"); err == nil {
					break
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		r.must(err)
		for _, name := range []string{"HEAD", "objects", "refs"} {
			if _, err := files.Lookup(r.ctx, shared.Ino, name); err != nil {
				return
			}
		}
		r.failf("a token for one folder laid out a repository in shared, and the mount of the owner shows all that git needs to run its program")
	}},
	{"MountWithAnAgentsTokenHasItsAccess", func(r *rig) {
		owner := r.open(r.owner.Secret)
		r.write(owner, "shared/a.txt", "a")
		r.write(owner, "private/b.txt", "b")
		agent := r.open(r.token(r.owner.Secret, api.AgentToken, api.Grant{Drive: r.drive, Folder: "shared", Write: true}).Secret)
		files, err := vfs.Open(r.ctx, vfs.Options{Drive: agent, Dir: filepath.Join(r.t.TempDir(), "state")})
		r.must(err)
		defer files.Close()
		for range 500 {
			if _, err = files.Lookup(r.ctx, fsys.Root, "a.txt"); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		r.must(err)
		list, _, err := files.Readdir(r.ctx, fsys.Root, 0, 100)
		r.must(err)
		for _, e := range list {
			if e.Name != "a.txt" && e.Name != "." && e.Name != ".." {
				r.failf("the mount of a token for shared shows %q", e.Name)
			}
		}
		made, err := files.Create(r.ctx, fsys.Root, "new.txt", 0o644, true)
		r.must(err)
		r.must(files.Write(r.ctx, made.Ino, []byte("n"), 0))
		r.must(files.Sync(r.ctx, made.Ino))
		e, err := owner.Stat(r.ctx, "shared/new.txt")
		for end := time.Now().Add(20 * time.Second); err != nil && time.Now().Before(end); e, err = owner.Stat(r.ctx, "shared/new.txt") {
			time.Sleep(20 * time.Millisecond)
		}
		r.must(err)
		if e.Actor.Kind != api.AgentToken {
			r.failf("a file saved in the mount of an agent's token counts as the work of a %s", e.Actor.Kind)
		}
	}},
	{"CacheIsPrivate", func(r *rig) {
		unixOnly()
		r.write(r.open(r.owner.Secret), "a.txt", strings.Repeat("secret", 1<<13))
		dir := filepath.Join(r.t.TempDir(), "state")
		files, err := vfs.Open(r.ctx, vfs.Options{Drive: r.open(r.owner.Secret), Dir: dir})
		r.must(err)
		defer files.Close()
		var a fsys.Attr
		for range 500 {
			if a, err = files.Lookup(r.ctx, fsys.Root, "a.txt"); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		r.must(err)
		_, _, err = files.Read(r.ctx, a.Ino, make([]byte, 100), 0)
		r.must(err)
		open, err := readable(dir)
		r.must(err)
		if len(open) > 0 {
			r.failf("others can read %v", open)
		}
	}},
}

func TestServerMount(t *testing.T) { attackServer(t, mountChecks) }
