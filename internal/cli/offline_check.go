//go:build unix

package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mount/readonly"
	"github.com/bonito-labs/drive/internal/mount/vfs"
	"github.com/bonito-labs/drive/internal/names"
)

func init() {
	register(Command{Name: "offline check", Summary: "Check cached files from an unmounted drive", Run: offlineCheckCommand})
}

func offlineCheckCommand(ctx context.Context, env Env, args []string) error {
	set := flags("offline check")
	asJSON := set.Bool("json", false, "print JSON")
	var id string
	set.Func("if-id", "require this folder `ID` from an earlier check", func(value string) error {
		if value == "" {
			return errors.New("supply the folder ID from an earlier check")
		}
		id = value
		return nil
	})
	const usage = "offline check [options] MOUNT FOLDER"
	rest, ok, err := parse(env, set, args, usage, 2)
	if !ok {
		if err == nil {
			fmt.Fprintln(env.Stdout, `Try bonito offline check "$HOME/Bonito/Team" Projects/Atlas
Use the exact path of an unmounted personal drive and a relative folder, or . for the root.
This checks only the saved drive listing. It skips local-only names.
Exit 0 means every listed file verified on disk now. Missing or unknown files exit 1.
No network access or pinning. The server may have changed and cached files can be evicted.

For a copy made with bonito export --for-offline, check its receipt with
  bonito export --check-offline FOLDER`)
		}
		return err
	}
	if !filepath.IsAbs(rest[0]) {
		return Usagef("give the absolute path where the drive was mounted")
	}
	if rest[1] != "." {
		if _, err := names.Clean(rest[1]); err != nil || names.Local(rest[1]) {
			return Usagef("give a relative drive folder, or . for the whole drive")
		}
	}
	if env.Getenv("BONITO_TOKEN") != "" {
		return api.Errorf(api.CodeForbidden, "Offline check needs a personal mount without BONITO_TOKEN.")
	}
	if err := noAgent(env); err != nil {
		return err
	}
	dir, err := configDir(env)
	if err != nil {
		return err
	}
	mount := filepath.Clean(rest[0])
	r, err := offlineMount(dir, mount)
	if err != nil {
		return err
	}
	target := vfs.OfflineFolder{DriveID: r.DriveID, Path: rest[1], IfID: id}
	result, err := vfs.CheckOffline(ctx, filepath.Join(r.state, "files"), target)
	if err != nil {
		return err
	}
	// A remount might have changed the selection before we took the lock.
	again, err := offlineMount(dir, mount)
	if err != nil || again.state != r.state || again.DriveID != r.DriveID {
		return errors.New("The saved mount changed during the check. Try again.")
	}
	if *asJSON {
		if err := printJSON(env.Stdout, result); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(env.Stdout, "%s (%s) on %s, saved sequence %d, epoch %s\n",
			clean(result.Folder), cmp.Or(clean(result.FolderID), "no saved ID"), clean(result.DriveID), result.Seq, clean(result.Epoch))
		if result.Incomplete != "" {
			fmt.Fprintln(env.Stdout, "Folder check incomplete.", result.Incomplete)
		}
		if total := result.Verified + result.Missing + result.Unknown; total > 0 {
			fmt.Fprintf(env.Stdout, "Verified %d of %d files on disk (%d bytes). %d missing or damaged, %d unknown.\n",
				result.Verified, total, result.VerifiedBytes, result.Missing, result.Unknown)
		} else if result.Incomplete == "" {
			fmt.Fprintln(env.Stdout, "The saved folder contains no files.")
		}
		for _, p := range result.Examples {
			fmt.Fprintf(env.Stdout, "  %s  %s\n", clean(p.Path), p.Message)
		}
		fmt.Fprintln(env.Stdout, "Saved listing only. Local-only names excluded. Nothing is pinned. Cached files can be evicted.")
	}
	if result.Status != "verified" {
		return Exit(ExitFailed, nil)
	}
	return nil
}

// Match the saved path exactly. Never probe the mount point, a control
// address or a server to resolve an ambiguous name.
func offlineMount(dir, mount string) (mountRecord, error) {
	var found mountRecord
	base := filepath.Join(dir, mountsFolder)
	absent := api.Errorf(api.CodeNotFound, "No saved mount at %s. For an exported copy, run bonito export --check-offline FOLDER.", mount)
	if err := readonly.Check(base, fs.ModeDir); errors.Is(err, fs.ErrNotExist) {
		return found, absent
	} else if err != nil {
		return found, err
	}
	f, err := os.Open(base)
	if err != nil {
		return found, err
	}
	defer f.Close()
	// A partial scan could pick the wrong drive after path reuse. Bound the
	// number and size of records, and never open a link or a special file.
	list, err := f.ReadDir(4097)
	if err != nil && err != io.EOF || len(list) > 4096 {
		return found, errors.New("Cannot check all saved mounts.")
	}
	for _, e := range list {
		if e.Type()&fs.ModeSymlink != 0 {
			return found, errors.New("Cannot verify linked mount state.")
		}
		if !e.IsDir() {
			continue
		}
		state := filepath.Join(base, e.Name())
		info, err := os.Lstat(filepath.Join(state, mountFile))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
			return found, errors.New("Cannot verify a saved mount record.")
		}
		r, err := readMount(state)
		if err != nil {
			return found, err
		}
		if r.Folder != mount {
			continue
		}
		if found.state != "" {
			return found, errors.New("More than one saved mount used that folder.")
		}
		found = r
	}
	if found.state == "" {
		return found, absent
	}
	if found.Address != "" || found.PID != 0 || found.Key != "" || found.Instance != "" {
		return found, errors.New("This mount has not closed cleanly. Unmount it before checking.")
	}
	if found.DriveID == "" || found.who() != "" || found.Scope != "" || found.Prefix != "" ||
		filepath.Base(found.state) != mountKey(found.DriveID, "", "") {
		return found, errors.New("Cannot verify a personal, full-drive mount at that path.")
	}
	return found, nil
}
