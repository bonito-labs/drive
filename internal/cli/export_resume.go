package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
)

// An as-of request newer than a restored server's tip can return the tip.
// Check the first page against Info too. Older servers omit Snapshot.
type exportResumeDrive struct {
	api.Drive
	epoch string
}

func (d exportResumeDrive) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	page, err := d.Drive.List(ctx, opt)
	if s := page.Snapshot; err == nil && s != nil && (s.Epoch != d.epoch || s.Seq < opt.AsOf) {
		return api.EntryPage{}, api.Errorf(api.CodeStale, "The drive changed before the folder could be listed. Check the drive before resuming.")
	}
	return page, err
}

// os.OpenRoot follows links in the destination itself. Start at the volume
// and open each real folder in turn, including when creating a new path.
func openExportFolder(folder string, create bool) (*os.Root, error) {
	abs, err := filepath.Abs(folder)
	if err != nil {
		return nil, err
	}
	// macOS puts temporary folders below these system aliases. Walk their
	// physical paths and continue to reject links below them.
	if runtime.GOOS == "darwin" {
		top, _, _ := strings.Cut(strings.TrimPrefix(abs, "/"), "/")
		if top == "tmp" || top == "var" {
			if to, err := os.Readlink("/" + top); err == nil && to == "private/"+top {
				abs = "/private" + abs
			}
		}
	}
	abs = longParent(abs)
	base := filepath.VolumeName(abs) + string(filepath.Separator)
	root, err := os.OpenRoot(base)
	if err != nil || len(abs) <= len(base) {
		return root, err
	}
	defer root.Close()
	rel := filepath.ToSlash(abs[len(base):])
	if !create {
		return exportSubdir(root, rel, false)
	}
	// A folder that appeared while we listed the drive was never checked.
	// Make any missing parents, but require the destination itself to be new.
	if i := strings.LastIndexByte(rel, '/'); i >= 0 {
		root, err = exportSubdir(root, rel[:i], true)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		rel = rel[i+1:]
	}
	if err := root.Mkdir(rel, 0o755); err != nil {
		return nil, err
	}
	return exportChild(root, rel, false)
}

// Pin each directory while opening the next. Root permits relative links
// inside it, so check each component even if the link points to a sibling.
func exportSubdir(root *os.Root, dir string, create bool) (*os.Root, error) {
	at := root
	for name := range strings.SplitSeq(dir, "/") {
		next, err := exportChild(at, name, create)
		if at != root {
			at.Close()
		}
		if err != nil {
			return nil, err
		}
		at = next
	}
	return at, nil
}

func exportChild(parent *os.Root, name string, create bool) (*os.Root, error) {
	before, err := parent.Lstat(name)
	if create && errors.Is(err, fs.ErrNotExist) {
		if err := parent.Mkdir(name, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		before, err = parent.Lstat(name)
	}
	if err != nil {
		return nil, err
	}
	if !before.IsDir() {
		return nil, fmt.Errorf("%s is a link or is not a folder. Choose the actual folder.", oneLine(filepath.Join(parent.Name(), name)))
	}
	if err := shortNameTaken(parent, name); err != nil {
		return nil, err
	}
	sub, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := sub.Lstat(".")
	if err != nil || !os.SameFile(before, opened) {
		sub.Close()
		return nil, errors.New("The folder changed while it was opened.")
	}
	return sub, nil
}

// A download may outlive its directory name. Never publish to a directory
// that was moved aside, even when its old name now reaches another folder.
func checkExportFolder(dir *os.Root) error {
	here, err := dir.Lstat(".")
	if err != nil {
		return err
	}
	current, err := openExportFolder(dir.Name(), false)
	if err != nil {
		return err
	}
	defer current.Close()
	info, err := current.Lstat(".")
	if err != nil || !os.SameFile(here, info) {
		return errors.New("The destination folder moved during the export.")
	}
	return nil
}

func checkExportRecord(root *os.Root, state exportState) error {
	st, err := root.Lstat(exportMark)
	if err != nil {
		return err
	}
	want, _ := json.Marshal(state)
	if st.Mode().IsRegular() && st.Mode()&0o111 == 0 && st.Size() == int64(len(want)) {
		if got, err := root.ReadFile(exportMark); err == nil && bytes.Equal(got, want) {
			return nil
		}
	}
	return errors.New("The export record changed. Check the folder before resuming.")
}
