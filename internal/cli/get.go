package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/names"
)

const getByIDHint = "bonito get --file-id ID [--rev N] LOCAL"

func init() {
	registerFiles("get", "Save a file from the drive here", `Usage: bonito get [--resume] [--rev N] PATH [LOCAL]
       bonito get --file-id ID [--rev N] [LOCAL] [--resume]

  bonito get reports/q3.pdf
  bonito get --resume backups/image.dat saved.dat
  bonito get --rev 4 notes.md notes-old.md
  bonito get --file-id ID --rev 4 saved.md

Use the id from bonito cat --json or bonito get --json on the same drive.
Find earlier revisions with bonito history --file-id ID --json.
With --file-id the default name is the current or last visible file name.

LOCAL is a new file name or an existing folder. Without it, the file goes in
the current folder. Bonito checks the whole file before saving it and never
replaces a file or link. The destination disk must support hard links.

Use --resume on the first try and on retries. After Ctrl+C or a connection
loss, Bonito keeps completed blocks as plaintext in a .bonito-get-*.part
file beside the destination. A retry checks each block and needs space for
a new copy. If the file moved or changed, use the --file-id and --rev from
the interruption message with the same local name. To start another
revision, choose a different LOCAL.

  --resume      keep progress on interruption and remove it after saving
  --file-id ID  save one file by id, even if another file took its name
  --rev N       save an earlier revision from bonito history PATH
`, func(flags *flag.FlagSet) fileRun {
		fileID := readIDFlag(flags)
		rev := flags.Int64("rev", 0, "")
		resume := flags.Bool("resume", false, "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			byID := *fileID != ""
			var p string
			var err error
			if !byID {
				if len(args) < 1 || len(args) > 2 {
					return Usagef("give one file, and at most one place to save it.")
				}
				p, args = args[0], args[1:]
			} else if len(args) > 1 {
				return Usagef("with --file-id, give at most one local place to save the file.")
			}
			if c.given("rev") && *rev <= 0 {
				return Usagef("--rev needs a revision above 0.")
			}
			var local string
			if len(args) == 1 {
				local = args[0]
				if local == "" || local == "-" {
					return Usagef("give a file name or a folder. Use bonito cat to print a file.")
				}
			}
			if !byID {
				if p, err = c.readPath(ctx, p); err != nil {
					return err
				}
			}
			d, err := c.openRead(ctx, *fileID)
			if err != nil {
				return err
			}
			id, err := lookupReadID(ctx, d, p, *fileID)
			if err != nil {
				return err
			}
			var dest string
			if !byID {
				if dest, err = savePlace(local, p); err != nil {
					return err
				}
				if *resume {
					// Pin both manifest lookups to the ID we resolved from the path.
					d = checkedReadDrive{d}
				}
			}
			m, err := d.Manifest(ctx, id, *rev)
			if err != nil {
				return revisionError(p, id, *rev, err)
			}
			if byID {
				p = m.Entry.Path
				if dest, err = savePlaceFor(local, p, getByIDHint); err != nil {
					return err
				}
			}
			if err := c.saveDownload(ctx, d, m, dest, *resume); err != nil {
				return err
			}
			c.saw(ctx, d, api.Read{ID: m.Entry.ID, Rev: m.Entry.Rev})
			if c.json {
				err = c.printJSON(struct {
					Path  string `json:"path"`
					ID    string `json:"id"`
					Rev   int64  `json:"rev"`
					Size  int64  `json:"size"`
					Local string `json:"local"`
				}{p, m.Entry.ID, m.Entry.Rev, m.Entry.Size, dest})
			} else {
				_, err = fmt.Fprintf(c.env.Stdout, "%s rev %d\n", oneLine(dest), m.Entry.Rev)
			}
			if err != nil {
				return fmt.Errorf("%s was saved, but the result could not be printed. %w", oneLine(dest), err)
			}
			return nil
		}
	})
}

func alreadyThere(dest string) error {
	return api.Errorf(api.CodeExists, "%s is already there. Give another name.", oneLine(dest))
}

func savePlace(local, p string) (string, error) {
	return savePlaceFor(local, p, "bonito get PATH LOCAL")
}

func savePlaceFor(local, p, hint string) (string, error) {
	if local != "" {
		info, err := os.Lstat(filepath.Clean(local))
		if errors.Is(err, fs.ErrNotExist) && !os.IsPathSeparator(local[len(local)-1]) {
			return local, nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", api.Errorf(api.CodeExists, "%s is already there as a link. Choose the actual folder or a new file name.", oneLine(local))
		}
		if !info.IsDir() {
			return "", alreadyThere(local)
		}
	}
	if p == "" {
		return "", fmt.Errorf("the drive did not return a file name for that id. Give another name with %s", hint)
	}
	_, name := names.Split(p)
	if name != safeName(name, runtime.GOOS) || names.Repository(name) || !filepath.IsLocal(name) {
		return "", fmt.Errorf("%s has a name that is not safe on this computer. Give another name with %s", p, hint)
	}
	return filepath.Join(local, name), nil
}

func (c *fileCall) saveDownload(ctx context.Context, d api.Drive, m api.Manifest, dest string, resume bool) error {
	notes := c.env.Stderr
	root, err := os.OpenRoot(filepath.Dir(dest))
	if err != nil {
		return err
	}
	defer root.Close()
	name := filepath.Base(dest)
	if _, err := root.Lstat(name); err == nil {
		return alreadyThere(dest)
	} else if !errors.Is(err, fs.ErrNotExist) {
		// On Windows root cannot look at a file that another program holds
		// alone, but os.Lstat can.
		if _, err := os.Lstat(dest); err == nil {
			return alreadyThere(dest)
		}
		return err
	}
	mode := fs.FileMode(0o600)
	if m.Entry.Exec {
		mode = 0o700
	}
	tmp := exportTemp + api.NewKey()
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	var created fs.FileInfo
	if resume {
		created, err = f.Stat()
		if err != nil {
			f.Close()
			return err
		}
	}
	ours := func() bool {
		if !resume {
			return true
		}
		now, err := root.Lstat(tmp)
		return err == nil && os.SameFile(created, now)
	}
	defer func() {
		if !ours() {
			return
		}
		// Once saved, tmp is a second name of dest, so it must not stay unseen.
		if err := root.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(notes, "The temporary file %s is still there. Delete it later. That does not change %s. %v\n",
				oneLine(filepath.Join(filepath.Dir(dest), tmp)), oneLine(dest), err)
		}
	}()
	var part *getPart
	if resume {
		part, err = c.resumeGet(ctx, d, m, root, dest, f)
	} else {
		err = client.Download(ctx, d, m, f)
	}
	if err == nil {
		err = f.Sync()
	}
	if err == nil && part != nil {
		err = part.confirm(ctx, d)
	}
	if part != nil && (err == nil || keepGetProgress(err)) {
		// The handle stays valid if the user moves this folder aside.
		// Do not publish the file or a checkpoint under its old name.
		opened, openErr := root.Lstat(".")
		current, statErr := os.Lstat(root.Name())
		if openErr != nil || statErr != nil || !os.SameFile(opened, current) {
			err = api.Errorf(api.CodeStale, "The destination folder changed during the download.")
		}
	}
	if err != nil && part != nil && keepGetProgress(err) && ours() {
		part.keep(f, tmp, c)
	} else if closed := f.Close(); err == nil {
		err = closed
	}
	if err == nil && !ours() {
		err = api.Errorf(api.CodeStale, "The temporary file changed during the download.")
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return fmt.Errorf("Stopped before saving %s.", oneLine(dest))
		}
		return api.Errorf(api.CodeOf(err), "%s was not saved. %s", oneLine(dest), message(err))
	}
	// A rename can overwrite a file that arrived during the download.
	if err := root.Link(tmp, name); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return alreadyThere(dest)
		}
		if link, ok := err.(*os.LinkError); ok {
			err = link.Err
		}
		return fmt.Errorf("%s was not saved. Choose a writable folder on a disk that supports hard links. %w", oneLine(dest), err)
	}
	if part != nil && part.old != nil {
		if err := part.updateOld(""); err != nil {
			fmt.Fprintf(notes, "Saved %s. Could not remove %s. %v\n", oneLine(dest), oneLine(part.path()), err)
		}
	}
	return nil
}
