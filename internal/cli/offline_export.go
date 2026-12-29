package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// eachOfflineEntry pins every page to the initial sequence. The snapshot on
// a page describes the server at read time, which may already be ahead.
func eachOfflineEntry(ctx context.Context, d offlineMetadata, info api.DriveInfo, opt api.ListOptions, visit func(api.Entry) error) error {
	if info.Seq == 0 {
		// AsOf 0 means "now", so a later listing could include new files.
		return ctx.Err()
	}
	opt.AsOf = info.Seq
	observed := info.Seq
	cursors := map[string]bool{}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := d.List(ctx, opt)
		if err != nil {
			return err
		}
		if page.Snapshot == nil || page.Snapshot.Epoch != info.Epoch || page.Snapshot.Seq < observed {
			return errors.New("Cannot verify the drive snapshot. Check the server and try again.")
		}
		observed = page.Snapshot.Seq
		for _, e := range page.Entries {
			if e.Deleted || e.Rev < 1 || e.Rev > info.Seq || !names.Within(e.Path, info.Prefix) ||
				!names.Within(e.Path, opt.Folder) || e.Path == opt.Folder {
				return fmt.Errorf("Unexpected entry at snapshot %d: %s.", info.Seq, oneLine(e.Path))
			}
			if err := visit(e); err != nil {
				return err
			}
		}
		if page.Cursor == "" {
			return ctx.Err()
		}
		if cursors[page.Cursor] {
			return errors.New("The server repeated a listing cursor. Try again.")
		}
		cursors[page.Cursor] = true
		opt.Cursor = page.Cursor
	}
}

// offlinePlan includes the selected folder itself. Its identity matters even
// if it is empty or someone later reuses its original name.
func offlinePlan(ctx context.Context, d offlineMetadata, info api.DriveInfo, part string) (offlineReceipt, []exportItem, error) {
	r := offlineReceipt{
		Version: offlineVersion, Drive: info.ID, Epoch: info.Epoch, Part: part,
		Prefix: info.Prefix, Seq: info.Seq, Entries: []offlineEntry{},
	}
	if !names.Within(part, info.Prefix) {
		return r, nil, api.Errorf(api.CodeForbidden, "Select a folder within %s.", oneLine(info.Prefix))
	}
	if part != "" {
		parent, _ := names.Split(part)
		opt := api.ListOptions{Folder: parent, Glob: names.FileGlob(part, "")}
		err := eachOfflineEntry(ctx, d, info, opt, func(e api.Entry) error {
			if e.Path == part && e.Kind == api.Folder {
				r.Entries = append(r.Entries, offlineItem(e, "."))
			}
			return nil
		})
		if err != nil {
			return r, nil, err
		}
		if len(r.Entries) != 1 {
			return r, nil, fmt.Errorf("Cannot find the folder %s at snapshot %d.", oneLine(part), info.Seq)
		}
	}

	var entries []api.Entry
	opt := api.ListOptions{Folder: part, Recursive: true}
	err := eachOfflineEntry(ctx, d, info, opt, func(e api.Entry) error {
		entries = append(entries, e)
		return nil
	})
	if err != nil {
		return r, nil, err
	}
	items, _ := localPlan(entries, part, "windows")
	for _, it := range items {
		r.Entries = append(r.Entries, offlineItem(it.entry, it.local))
	}
	return r, items, validateOffline(r)
}

// prepareOffline only creates new paths. An interruption leaves the partial
// tree for inspection. Nothing can resume over an edit or refresh this tree.
func prepareOffline(ctx context.Context, d api.Drive, info api.DriveInfo, folder, part string) (offlineReceipt, error) {
	var empty offlineReceipt
	folder, err := offlineFolder(folder)
	if err != nil {
		return empty, err
	}
	for _, p := range []string{folder, offlineSidecar(folder)} {
		if _, err := os.Lstat(p); err == nil {
			return empty, fmt.Errorf("%s already exists. Choose a new folder.", oneLine(p))
		} else if !errors.Is(err, fs.ErrNotExist) {
			return empty, err
		}
	}
	r, items, err := offlinePlan(ctx, d, info, part)
	if err != nil {
		return empty, err
	}
	parent, err := os.OpenRoot(filepath.Dir(folder))
	if err != nil {
		return empty, err
	}
	defer parent.Close()
	base := filepath.Base(folder)
	if err := parent.Mkdir(base, 0o700); err != nil {
		return empty, err
	}
	original, err := parent.Lstat(base)
	if err != nil || !original.IsDir() || !offlinePlain(original) {
		return empty, errors.New("The new export folder changed during preparation.")
	}
	root, err := parent.OpenRoot(base)
	if err != nil {
		return empty, err
	}
	defer root.Close()
	if opened, err := root.Stat("."); err != nil || !offlinePlain(opened) || !os.SameFile(original, opened) {
		return empty, errors.New("The export folder changed while it was being opened.")
	}

	var largest int64
	shortNames := false
	for _, it := range items {
		largest = max(largest, it.entry.Size)
		shortNames = shortNames || strings.Contains(it.local, "~")
	}
	// Keep parents first. Give names like LONGFI~1.TXT priority over
	// siblings that might otherwise claim those names as Windows aliases.
	if shortNames {
		slices.SortStableFunc(items, func(a, b exportItem) int {
			return cmp.Or(cmp.Compare(strings.Count(a.local, "/"), strings.Count(b.local, "/")),
				strings.Compare(shortNameOrder(b.local), shortNameOrder(a.local)))
		})
	}
	buf := make([]byte, min(largest, api.BlockSize))
	for _, it := range items {
		if err := ctx.Err(); err != nil {
			return empty, err
		}
		if it.entry.Kind == api.Folder {
			err = root.Mkdir(it.local, 0o700)
		} else {
			err = offlineDownload(ctx, d, root, it, buf)
		}
		if err != nil {
			return empty, fmt.Errorf("Incomplete export at %s. Retry in a new folder. %w", oneLine(it.local), err)
		}
	}

	// Finish all remote calls before rereading the tree. A local edit made
	// while waiting for the server should also prevent publication.
	now, err := d.Info(ctx)
	if err != nil {
		return empty, err
	}
	if now.ID != info.ID || now.Epoch != info.Epoch || now.Prefix != info.Prefix || now.Seq < info.Seq {
		return empty, errors.New("The drive or access changed during preparation. Retry in a new folder.")
	}
	rows, err := compareOfflineLocal(ctx, folder, r)
	if err != nil {
		return empty, err
	}
	for _, row := range rows {
		if row.LocalStatus != "matched" {
			return empty, fmt.Errorf("Verification failed for %s (%s). Keep the files and retry in a new folder.", oneLine(row.Local), row.LocalStatus)
		}
	}
	if len(rows) != len(r.Entries) {
		return empty, errors.New("The export could not be completely verified. Retry in a new folder.")
	}
	if final, err := os.Lstat(folder); err != nil || !offlinePlain(final) || !os.SameFile(original, final) {
		return empty, errors.New("The export folder changed during preparation.")
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if err := writeOffline(parent, base, r); err != nil {
		return empty, err
	}
	return r, nil
}

// offlineDownload reads by identity and original revision, even after a
// move. A manifest can report the current path for an older revision.
func offlineDownload(ctx context.Context, d api.Drive, root *os.Root, it exportItem, buf []byte) error {
	e := it.entry
	src, err := api.OpenFile(ctx, d, e.ID, e.Rev)
	if err != nil {
		return err
	}
	m := src.Entry
	if m.ID != e.ID || m.Rev != e.Rev || m.Kind != api.File || m.Size != e.Size || m.CID != e.CID ||
		api.ContentID(e.Size, src.Blocks) != e.CID {
		return errors.New("The file manifest does not match the selected revision.")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := root.OpenFile(it.local, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	// Whole blocks make api.Reader verify each hash. The caller supplies one
	// reusable buffer even when many files exceed the block size.
	for i := range api.BlockCount(e.Size) {
		block := buf[:api.BlockLen(e.Size, i)]
		if err = ctx.Err(); err != nil {
			break
		}
		if _, err = src.ReadAt(block, i*api.BlockSize); err != nil {
			break
		}
		if _, err = f.Write(block); err != nil {
			break
		}
	}
	written, statErr := f.Stat()
	if err = errors.Join(err, statErr, f.Close()); err != nil {
		return err
	}
	current, err := root.Lstat(it.local)
	if err != nil || !offlinePlain(current) || !os.SameFile(written, current) || current.Size() != e.Size {
		return errors.New("The file changed while it was being written.")
	}
	return root.Chtimes(it.local, time.Time{}, e.ModTime)
}
