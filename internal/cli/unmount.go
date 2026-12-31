package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

func init() {
	register(Command{Name: "unmount", Summary: "Take a drive's folder away again", Run: unmountCommand})
}

// errOtherMount means that a mount is not the one with the instance asked for.
var errOtherMount = errors.New("Cannot verify this mount instance. Nothing was unmounted. Run bonito status to check what is mounted.")

func unmountCommand(ctx context.Context, env Env, args []string) error {
	fs := flags("unmount")
	force := fs.Bool("force", false, "also when a program still uses the folder")
	all := fs.Bool("all", false, "unmount every drive")
	keep := fs.Bool("keep", false, "still mount it again at the next login")
	var instance string
	fs.Func("if-instance", "unmount only the mount with this `ID` from mount --json (requires FOLDER or DRIVE)", func(id string) error {
		if id == "" {
			return errors.New("supply the mount instance from mount --json")
		}
		instance = id
		return nil
	})
	const usage = "unmount [options] [FOLDER | DRIVE]"
	dropKeys()
	rest, ok, err := parse(env, fs, args, usage, -1)
	if !ok {
		return err
	}
	if len(rest) > 1 || *all && len(rest) > 0 {
		return Usagef("type it as: bonito %s", usage)
	}
	if instance != "" && len(rest) == 0 {
		return Usagef("name the folder to unmount with --if-instance.")
	}
	dir := ""
	if c, err := config.Load(env.Getenv); err == nil {
		dir = c.Dir()
	} else if dir = usualConfigDir(env); dir == "" || !*keep || len(rest) != 1 || !filepath.IsAbs(rest[0]) {
		return err
	}
	var on []mountRecord
	for _, r := range everyMount(dir) {
		if r.Address != "" {
			if s, ok := r.live(ctx); ok {
				r.Folder = s.Folder // it moves along when a folder above it is renamed
			}
			on = append(on, r)
		}
	}
	var chosen []mountRecord
	switch {
	case *all, len(rest) == 0 && len(on) == 1:
		chosen = on
	case len(rest) == 0 && len(on) > 1:
		var list []string
		for _, r := range on {
			list = append(list, clean(r.Folder))
		}
		return Usagef("say which one, or add --all: %s", strings.Join(list, ", "))
	case len(rest) == 1:
		for _, r := range on {
			if r.called(rest[0]) {
				chosen = append(chosen, r)
			}
		}
		if instance != "" && len(chosen) > 0 {
			chosen = slices.DeleteFunc(chosen, func(r mountRecord) bool { return r.Instance != instance })
			if len(chosen) == 0 {
				return errOtherMount
			}
		}
		if len(chosen) > 1 {
			return Usagef("several mounted drives are called %s. Name the folder instead", clean(rest[0]))
		}
	}
	// Also a drive that is not mounted now must not come back at the next login.
	forgot := false
	for _, r := range everyMount(dir) {
		named := func(k mountRecord) bool { return k.state == r.state }
		if *keep || instance != "" || !keptMount(r.state) || slices.ContainsFunc(chosen, named) || !*all && (len(rest) == 0 || len(chosen) > 0) {
			continue
		}
		if *all || r.called(rest[0]) {
			unkeepMount(r.state)
			forgot = true
			fmt.Fprintf(env.Stdout, "%s will not be mounted at login.\n", clean(r.Folder))
		}
	}
	if len(chosen) == 0 {
		if forgot {
			return nil
		}
		if len(rest) == 1 {
			return fmt.Errorf("%s is not mounted. Run bonito status to see what is.", clean(rest[0]))
		}
		fmt.Fprintln(env.Stdout, "No drive is mounted.")
		return nil
	}
	var errs []error
	for _, r := range chosen {
		out, err := endMount(ctx, r, *force, *force && instance == "")
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !*keep {
			unkeepMount(r.state)
		}
		fmt.Fprintf(env.Stdout, "Unmounted %s.\n", clean(r.Folder))
		uncertain := r.warnInterrupted(env.Stdout)
		if left := out.Left - len(out.Cut); left > 0 {
			changes := unsentWords(left, without(out.Unsent, out.Cut))
			if uncertain {
				fmt.Fprintf(env.Stdout, "Not sent yet: %s. Run %s to check for updates.\n", changes, r.command())
			} else {
				fmt.Fprintf(env.Stdout, "Not sent yet: %s. Nothing is lost. This computer keeps it and sends it the next time you run %s.\n", changes, r.command())
			}
		}
		if len(out.Cut) > 0 {
			fmt.Fprintf(env.Stdout, "Not saved: %s. Not all of it could be written to the disk of this computer, so it was not sent. Make room if the disk is full, then save it again.\n",
				unsentWords(len(out.Cut), out.Cut))
		}
	}
	return errors.Join(errs...)
}

// called says whether a person means this mount. A whole path is a folder and
// never the name of a drive.
func (r mountRecord) called(arg string) bool {
	if !filepath.IsAbs(arg) && (r.Drive == arg || r.Server+"/"+r.Drive == arg) {
		return true
	}
	folder, err := filepath.Abs(arg)
	return err == nil && sameFolder(folder, r.Folder)
}

// usualConfigDir finds the folder of config.Load without reading the file in
// it. The records of the mounts are there and are enough to unmount a folder.
func usualConfigDir(env Env) string {
	if dir := env.Getenv("BONITO_HOME"); dir != "" {
		return dir
	}
	home := env.Getenv("HOME")
	base := env.Getenv("XDG_CONFIG_HOME")
	switch {
	case runtime.GOOS == "windows":
		base = env.Getenv("AppData")
	case home == "" && (runtime.GOOS == "darwin" || !filepath.IsAbs(base)):
		return ""
	case runtime.GOOS == "darwin":
		base = filepath.Join(home, "Library", "Application Support")
	case !filepath.IsAbs(base):
		base = filepath.Join(home, ".config")
	}
	if base == "" {
		return ""
	}
	return filepath.Join(base, "bonito")
}

func without(paths, those []string) []string {
	return slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return slices.Contains(those, p) })
}

func unsentWords(count int, paths []string) string {
	list := listed(count, paths)
	if list != "" {
		list = " (" + list + ")"
	}
	return counted(count, "change") + list
}

func listed(count int, paths []string) string {
	shown := slices.Clone(paths[:min(len(paths), 3)])
	for i := range shown {
		shown[i] = clean(shown[i])
	}
	list := strings.Join(shown, ", ")
	if more := count - len(shown); more > 0 && list != "" {
		list += fmt.Sprintf(" and %d more", more)
	}
	return list
}

// stopMount unmounts one drive. A process that is gone or hangs cannot do it
// itself any more.
func stopMount(ctx context.Context, r mountRecord, force bool) (stopReply, error) {
	return endMount(ctx, r, force, force)
}

// endMount is stopMount, where kill says whether a process that hangs may be
// ended. Only its number is known then, not whether it is still that mount.
func endMount(ctx context.Context, r mountRecord, force, kill bool) (stopReply, error) {
	var out stopReply
	if _, ok := r.live(ctx); ok {
		ctx, cancel := context.WithTimeout(ctx, stopWait)
		defer cancel()
		if err := r.ask(ctx, "/stop", stopRequest{force}, &out); err != nil {
			return out, fmt.Errorf("%s did not unmount: %w", clean(r.Folder), err)
		}
		if out.Error != "" {
			return out, errors.New(clean(out.Error))
		}
		return out, nil
	}
	files := filepath.Join(r.state, "files")
	waiting, err := vfs.Waiting(files)
	busy := errors.Is(err, vfs.ErrBusy)
	if busy {
		if force && !kill {
			return out, errOtherMount
		}
		if !force {
			return out, fmt.Errorf("The mount of %s does not answer. Try again in a moment, or add --force.", clean(r.Folder))
		}
		if err := stopProcess(r.PID); err != nil {
			return out, fmt.Errorf("Cannot stop process %d: %w", r.PID, err)
		}
	} else if err != nil {
		return out, err
	}
	cut, _ := vfs.Cut(files)
	if !busy {
		// No new mount of the drive starts while this is held.
		again := fmt.Errorf("%s was mounted again in the meantime, so it stays.", clean(r.Folder))
		lock, err := vfs.Lock(files)
		if errors.Is(err, vfs.ErrBusy) {
			return out, again
		} else if err != nil {
			return out, err
		}
		defer lock.Close()
		if now, err := readMount(r.state); err != nil {
			return out, err
		} else if now.Key != r.Key || now.Instance != r.Instance {
			return out, again
		}
	}
	if err := detachDead(r.state); err != nil {
		return out, err
	}
	r.PID, r.Address, r.Key, r.Instance = 0, "", "", ""
	return stopReply{Left: len(waiting), Unsent: waiting, Cut: cut}, r.save()
}

// leaveServer unmounts the drives of a saved server before this computer signs
// out of it. Changes that could not be sent stay on this computer, and go out
// after signing in again and mounting the drive. Unless force is set it then
// refuses, and the drives are left unmounted.
func leaveServer(ctx context.Context, config, server string, force bool) error {
	for _, r := range everyMount(config) {
		if r.Server != server {
			continue
		}
		var left stopReply
		var err error
		if r.Address != "" {
			left, err = stopMount(ctx, r, force)
		} else {
			left.Unsent, err = vfs.Waiting(filepath.Join(r.state, "files"))
			left.Left = len(left.Unsent)
		}
		if err != nil {
			return err
		}
		unkeepMount(r.state)
		if left.Left > 0 && !force {
			return fmt.Errorf("Not sent yet from %s: %s. Run %s and wait until bonito status says that everything is saved, or add --yes to sign out and keep them on this computer.",
				clean(r.Folder), unsentWords(left.Left, left.Unsent), r.command())
		}
	}
	return nil
}
