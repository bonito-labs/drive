package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"path/filepath"

	"github.com/bonito-labs/drive/internal/cloud"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/server"
	"github.com/bonito-labs/drive/internal/store"
)

func init() {
	register(Command{Name: "cloud space", Summary: "Show or limit what your drives take on this computer's disk", Run: cloudSpace})
}

// sharedMountCache is what a mounted folder keeps by itself when its server is
// on this computer and keeps the large files that were used lately too.
const sharedMountCache = 1 << 30

func cloudSpace(ctx context.Context, env Env, args []string) error {
	fs := flags("cloud space")
	data := fs.String("data", "", dataHelp)
	keep := fs.Int64("keep", 0, "keep at most this many `GB` of large files here, the ones used last; the project keeps all")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, ok, err := parse(env, fs, args, "cloud space [--keep GB]", 0); !ok {
		return err
	}
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == "keep" })
	if given && (*keep < 1 || *keep > 1<<20) {
		return Usagef("--keep takes a whole number of GB, such as 5.")
	}
	if err := noAgent(env); err != nil {
		return err
	}
	dir, err := dataFolder(env, *data)
	if err != nil {
		return err
	}
	if place, err := cloud.Of(dir); err != nil {
		return err
	} else if place == nil {
		return errors.New("Not connected. The drives of this computer are only on it, so all of their files stay here.")
	}
	run, on := running(ctx, dir)
	if !on {
		return errors.New("The server is not running. Start it with bonito up, then try again.")
	}
	s, err := spaceOf(ctx, dir, run.URL, *keep*1e9)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(env.Stdout, s)
	}
	w := env.Stdout
	fmt.Fprintf(w, "On this computer:\n  Names, history, small files and search: %s\n  Large files used lately: %s, at most %s\n", readable(s.Database), readable(s.Kept), readable(s.Most))
	if s.Earlier > 0 {
		fmt.Fprintf(w, "  Large files from before you connected it: %s\n", readable(s.Earlier))
	}
	fmt.Fprintf(w, "A mounted folder keeps up to %s more, and what is not sent yet.\n", readable(sharedMountCache))
	switch {
	case s.Earlier > 0 && *keep > 0:
		fmt.Fprintln(w, "Those from before are not in the project, or not whole, so they stay here.")
	case s.Earlier > 0:
		fmt.Fprintln(w, "To remove those that the project has, and keep at most 5 GB of large files: bonito cloud space --keep 5")
	case *keep == 0:
		fmt.Fprintln(w, "To keep less, such as 5 GB of large files: bonito cloud space --keep 5")
	}
	return nil
}

// spaceOf asks the server of this computer. With keep it first removes the old
// copies that the storage is seen to have, and keeps at most that much.
func spaceOf(ctx context.Context, dir, url string, keep int64) (s store.Space, err error) {
	err = server.Local(ctx, dir, url, "admin", server.Admin{Do: "space", Bytes: keep}, &s, nil)
	return s, err
}

// offerSpace says what the large files from before a computer was connected
// take there, and removes them if a person agrees.
func offerSpace(ctx context.Context, env Env, dir, url, project string, s store.Space, asks bool) {
	const later = "To remove them later: bonito cloud space --keep 5"
	text := fmt.Sprintf("Old copies of your large files take %s on this computer.", readable(s.Earlier))
	if !asks {
		fmt.Fprintf(env.Stdout, "\n%s\n%s\n", text, later)
		return
	}
	yes, err := ask(ctx, env, fmt.Sprintf("\n%s They are in %s too, so they can go. Opening one of them after that needs the internet. Large files you use from now on stay here, up to %s.\nRemove the old copies now?", text, project, readable(s.Most)))
	if err != nil || !yes {
		fmt.Fprintf(env.Stdout, "They stay. %s\n", later)
		return
	}
	after, err := spaceOf(ctx, dir, url, s.Most)
	if err != nil {
		fmt.Fprintf(env.Stderr, "They were not all removed: %s\n%s\n", clean(message(err)), later)
		return
	}
	fmt.Fprintf(env.Stdout, "Removed. That freed %s.\n", readable(s.Earlier-after.Earlier))
	if after.Earlier > 0 {
		fmt.Fprintf(env.Stdout, "%s stay here, because %s does not have them, or not whole.\n", readable(after.Earlier), project)
	}
}

// connectedHere reports whether the server at an address is one of this computer
// that shares its drives. Without a running server it cannot tell a tunnel apart.
func connectedHere(env Env, url string) bool {
	if !onThisComputer(url) {
		return false
	}
	home, err := configDir(env)
	if err != nil {
		return false
	}
	for _, dir := range []string{filepath.Join(home, "server"), readAutostart(home).Server} {
		if dir == "" {
			continue
		}
		if run, err := readRun(dir); err == nil && run.URL != url {
			continue
		}
		if place, err := cloud.Of(dir); err == nil && place != nil {
			return true
		}
	}
	return false
}

// cacheSize is how much of the drive the folder may keep, or 0 for the usual.
func (r mountRecord) cacheSize(env Env) int64 {
	if r.Cache > 0 {
		return r.Cache
	}
	c, err := config.Load(env.Getenv)
	if err != nil {
		return 0
	}
	for _, s := range c.Servers {
		if s.Name == r.Server && connectedHere(env, s.URL) {
			return sharedMountCache
		}
	}
	return 0
}
