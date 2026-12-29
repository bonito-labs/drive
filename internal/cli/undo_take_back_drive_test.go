package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/config"
)

// A printed take-back command can be typed after the usual drive has changed, or
// after the name in it belongs to another drive. It must still find the drive it
// came from. Every drive below gets the same commit numbers, so that a command
// which goes astray really changes something.
func TestTakeBackStaysOnItsDrive(t *testing.T) {
	setup := func(t *testing.T) *desk {
		d := newDesk(t)
		if _, err := d.owner.CreateDrive(t.Context(), "spare"); err != nil {
			t.Fatal(err)
		}
		if err := config.Update(d.getenv, func(c *config.Config) error {
			c.Default = "local/team"
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		d.at("spare", "a", "spare one")
		d.at("spare", "a", "spare two")
		d.at("spare", "a", "spare keep")
		return d
	}
	printed := func(t *testing.T, r result) []string {
		t.Helper()
		_, hint, ok := strings.Cut(r.out, "To take that back: bonito ")
		if !ok {
			t.Fatalf("no command in %q", r.out)
		}
		return append(strings.Fields(hint), "--yes")
	}
	reuse := func(d *desk) {
		d.ok("drive", "rename", "team", "old")
		d.ok("drive", "rename", "spare", "team")
	}

	for _, c := range []struct {
		name  string
		args  []string
		moves func(*desk)
		now   [2]string // what the intended and the other drive are then called
	}{
		{"undo, BONITO_DRIVE changes", []string{"undo", "2"},
			func(d *desk) { d.vars["BONITO_DRIVE"] = "spare" }, [2]string{"team", "spare"}},
		{"undo, saved default renamed", []string{"undo", "2"}, reuse, [2]string{"old", "team"}},
		{"undo, typed name reused", []string{"undo", "--drive", "team", "2"}, reuse, [2]string{"old", "team"}},
		{"restore, saved default renamed", []string{"restore", "--rev", "1", "a"}, reuse, [2]string{"old", "team"}},
		{"restore, path names a reused drive", []string{"restore", "--rev", "1", "team:a"}, reuse, [2]string{"old", "team"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := setup(t)
			d.at("team", "a", "one")
			d.at("team", "a", "two")
			args := c.args
			if args[0] == "undo" {
				args = append(args, "--yes")
			}
			back := printed(t, d.ok(args...))
			c.moves(d)
			d.ok(back...)
			d.reads(c.now[0], "a", "two")
			d.reads(c.now[1], "a", "spare keep")
		})
	}

	t.Run("explicit server and a name needing quotes", func(t *testing.T) {
		d := setup(t)
		const name = "Ann's team"
		info, err := d.owner.CreateDrive(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		d.at(name, "a", "original")
		r := d.ok("undo", "--drive", "local/"+name, "1", "--yes")
		if !strings.Contains(r.out, "on the drive local/"+name+". To take that back: bonito undo --drive local/"+info.ID+" 2") {
			t.Fatalf("expected the name first, then the ID in the command, got %q", r.out)
		}
		d.ok("drive", "rename", name, "old")
		d.ok("drive", "rename", "spare", name)
		d.ok(printed(t, r)...)
		d.reads("old", "a", "original")
		d.reads(name, "a", "spare keep")
	})

	t.Run("draft accept", func(t *testing.T) {
		d := setup(t)
		d.at("team", "a", "one")
		d.ok("draft", "new", "d1")
		d.at("team/d1", "a", "from the draft")
		r := d.ok("draft", "accept", "d1", "--yes")
		d.vars["BONITO_DRIVE"] = "spare"
		d.ok(printed(t, r)...)
		d.reads("team", "a", "one")
		d.reads("spare", "a", "spare keep")
	})

	t.Run("rm", func(t *testing.T) {
		d := setup(t)
		d.at("team", "a", "one")
		d.at("spare", "b", "stays in the trash")
		d.ok("rm", "--drive", "spare", "b")
		d.at("team", "b", "one")
		r := d.ok("rm", "b")
		_, hint, ok := strings.Cut(r.errOut, "and bonito restore ")
		hint, _, found := strings.Cut(hint, " brings one back.")
		if !ok || !found {
			t.Fatalf("no command in %q", r.errOut)
		}
		reuse(d)
		d.ok(append([]string{"restore"}, strings.Fields(strings.Replace(hint, "PATH", "b", 1))...)...)
		d.reads("old", "b", "one")
		d.fails("b", "cat", "--drive", "team", "b")
	})

	t.Run("agent shell", func(t *testing.T) {
		d := setup(t)
		if err := os.Mkdir(filepath.Join(d.vars["HOME"], ".claude"), 0o700); err != nil {
			t.Fatal(err)
		}
		d.at("team", "a", "one")
		d.at("team", "a", "two")
		d.ok("connect", "claude", "--yes", "--drive", "team")
		d.vars["CLAUDECODE"] = "1"
		back := printed(t, d.ok("undo", "2", "--yes"))
		d.vars["CLAUDECODE"] = ""
		reuse(d)
		d.ok(back...)
		d.reads("old", "a", "two")
		d.reads("team", "a", "spare keep")
	})

	t.Run("two servers", func(t *testing.T) {
		d, other := setup(t), newDesk(t)
		other.at("team", "a", "other one")
		other.at("team", "a", "other two")
		other.at("team", "a", "other keep")
		saved, err := config.Load(other.getenv)
		if err != nil {
			t.Fatal(err)
		}
		second := saved.Servers[0]
		second.Name = "other"
		if err := config.Update(d.getenv, func(c *config.Config) error {
			c.Set(second)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		d.at("local/team", "a", "one")
		d.at("local/team", "a", "two")
		d.vars["BONITO_DRIVE"] = "local/team"
		back := printed(t, d.ok("undo", "2", "--yes"))
		d.vars["BONITO_DRIVE"] = "other/team"
		if err := config.Update(d.getenv, func(c *config.Config) error {
			c.Default = "other/team"
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		d.ok(back...)
		d.reads("local/team", "a", "two")
		other.reads("team", "a", "other keep")
	})
}
