package vfs

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

func TestMergedFoldersKeepLocalOnlyFiles(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.mkdir("old"))
	a.do(a.save("old/doc", "doc"))
	b.waitRead("old/doc", "doc")
	b.do(b.save("old/.env", "OLD=1"))
	b.do(b.mkdir("old/node_modules"))
	b.do(b.save("old/node_modules/x.js", "x"))
	b.do(b.save("old/draft", "OLD=2"))
	b.do(b.move("old/draft", "old/.env.local"))
	b.flush()

	b.drive.partition(true)
	b.do(b.mkdir("new"))
	b.do(b.save("new/.env", "NEW=1"))
	b.do(b.save("new/.env.local", "NEW=2"))
	a.do(a.move("old", "new"))
	a.flush()
	b.drive.partition(false)
	b.waitRead("new/doc", "doc")
	b.flush()

	check := func(when string) {
		t.Helper()
		tree := b.tree()
		for path, want := range map[string]string{"new/.env": "NEW=1", "new/node_modules/x.js": "x", "new/doc": "doc"} {
			if tree[path] != want {
				t.Errorf("%s: %s is %q, want %q", when, path, tree[path], want)
			}
		}
		var texts []string
		for path, text := range tree {
			if strings.HasPrefix(path, "new/.env") {
				texts = append(texts, text)
			}
		}
		slices.Sort(texts)
		if want := []string{"NEW=1", "NEW=2", "OLD=1", "OLD=2"}; !slices.Equal(texts, want) {
			t.Errorf("%s: the local-only files are %q, want %q", when, texts, want)
		}
	}
	check("after the merge")
	b.do(b.fs.Close())
	b.open()
	b.waitRead("new/doc", "doc")
	check("after a restart")
	equal(t, "server", server(t, m), map[string]string{"new/": "", "new/doc": "doc"})
}

func TestJoinedFolderKeepsLocalOnlyFiles(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"one side", "both sides", "unavailable destination"} {
		t.Run(tc, func(t *testing.T) {
			m := apitest.NewMem("team")
			a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
			a.do(a.mkdir("old"))
			a.do(a.save("old/main.go", "package main"))
			b.waitRead("old/main.go", "package main")
			b.drive.partition(true)
			b.do(b.save("old/.env", "first"))
			b.do(b.mkdir("old/node_modules"))
			b.do(b.save("old/node_modules/x.js", "old module"))
			b.do(b.mkdir("lib"))
			b.do(b.save("lib/new.go", "package lib"))
			switch tc {
			case "both sides":
				b.do(b.save("lib/.env", "second"))
				b.do(b.mkdir("lib/node_modules"))
				b.do(b.save("lib/node_modules/x.js", "new module"))
			case "unavailable destination":
				// The cached local directory went away before the handover.
				b.do(b.save("lib/.env", "temporary"))
				b.do(b.remove("lib/.env"))
				ino, err := b.walk("lib")
				b.do(err)
				b.do(b.fs.local.Rmdir(bg, fsys.Root, strconv.FormatUint(uint64(ino), 10)))
			}
			a.do(a.move("old", "lib"))
			a.flush()
			b.drive.partition(false)
			b.waitRead("lib/main.go", "package main")
			b.flush()

			shared := map[string]string{"lib/": "", "lib/main.go": "package main", "lib/new.go": "package lib"}
			equal(t, "server", server(t, m), shared)
			seq := b.seq(m)
			tree := b.tree()
			var env, modules string
			for path, text := range tree {
				switch text {
				case "first":
					env = path
				case "old module":
					modules = strings.TrimSuffix(path, "x.js")
				}
			}
			want := map[string]string{"lib/": "", "lib/main.go": "package main", "lib/new.go": "package lib"}
			switch tc {
			case "one side":
				if env != "lib/.env" || modules != "lib/node_modules/" {
					t.Fatalf("local names changed: %q", tree)
				}
			case "both sides":
				if !strings.HasPrefix(env, "lib/.env") || !strings.HasPrefix(modules, "lib/node_modules (") {
					t.Fatalf("missing local copies: %q", tree)
				}
				want["lib/.env"], want["lib/node_modules/"], want["lib/node_modules/x.js"] = "second", "", "new module"
			case "unavailable destination":
				dir := strings.TrimSuffix(env, ".env")
				if !strings.HasPrefix(dir, "lib (") || modules != dir+"node_modules/" {
					t.Fatalf("missing local fallback: %q", tree)
				}
				want[dir] = ""
			}
			want[env], want[modules], want[modules+"x.js"] = "first", "", "old module"
			equal(t, "after reconnecting", tree, want)
			b.do(b.fs.Close())
			b.open()
			equal(t, "after a restart", b.tree(), want)

			// An editor saves by replacing the file. The conflict name must stay local.
			b.drive.partition(true)
			b.do(b.save("lib/scratch", "edited"))
			b.do(b.move("lib/scratch", env))
			b.do(b.save(modules+"y.js", "another module"))
			b.drive.partition(false)
			b.flush()
			want[env], want[modules+"y.js"] = "edited", "another module"
			equal(t, "after local edits", b.tree(), want)
			if got := b.seq(m); got != seq {
				t.Errorf("local edits advanced the server from %d to %d", seq, got)
			}
			equal(t, "server after local edits", server(t, m), shared)
		})
	}
}
