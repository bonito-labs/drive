package gitio

import (
	"context"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
)

func (w *walker) snapshot(s *api.Snapshot) error {
	// A later commit is fine. A restore can give the same sequence new meaning.
	if s != nil && (s.Epoch != w.opt.Info.Epoch || s.Seq < w.opt.UpTo) {
		return api.Errorf(api.CodeStale, "The drive changed during the export. Export into a new folder.")
	}
	return nil
}

func (w *walker) mismatch(seq int64) error {
	if seq == w.opt.After {
		return api.Errorf(api.CodeInternal, "This export does not match the files on the drive at commit %d. Export into a new folder.", seq)
	}
	advice := ""
	if w.opt.After > 0 {
		advice = " For a fresh Git export, choose a new folder."
	}
	return api.Errorf(api.CodeInternal, "The changes from the drive do not match its files at commit %d.%s To copy files without Git history, use bonito export --at %d with a new folder and the same drive or folder.", seq, advice, seq)
}

// A skipped file can still be missing on an export with no new changes.
func (w *walker) listedName(p string, seq int64) bool {
	if w.opt.gitName(p) {
		return true
	}
	if seq == w.opt.UpTo && w.opt.driveName(p) {
		w.stats.MissingDriveName = true
		w.stats.GitNames = append(w.stats.GitNames, p)
	}
	return false
}

// resume uses the listing already needed to continue an export. On a rerun
// with nothing to add, this is also the requested snapshot.
func (w *walker) resume(ctx context.Context) error {
	found := 0
	for _, n := range w.ids {
		if n.kids != nil {
			continue
		}
		p, inside := w.rel(n)
		if inside <= 0 || !w.listedName(p, w.opt.After) {
			continue
		}
		if blob, ok := w.opt.Have[p]; ok {
			if w.opt.Exec != nil && w.opt.Exec[p] != n.exec || w.opt.ContentIDs != nil && w.opt.ContentIDs[blob] != n.cid {
				return w.mismatch(w.opt.After)
			}
			found++
			n.inGit, w.have[n.cid] = true, blob
		} else if w.opt.After == w.opt.UpTo {
			if err := w.missing(ctx, p, n.id, n.rev); err != nil {
				return err
			}
		}
	}
	if found != len(w.opt.Have) {
		return w.mismatch(w.opt.After)
	}
	slices.Sort(w.stats.Missing)
	return nil
}

// A file listed at an earlier commit may have moved outside this access.
// If it can still be read, the change feed and listing disagree instead.
func (w *walker) missing(ctx context.Context, path, id string, rev int64) error {
	r, err := api.OpenFile(ctx, w.d, id, rev)
	if err == nil && r.Entry.Size > 0 {
		var b [1]byte
		_, err = r.ReadAt(b[:], 0)
	}
	switch api.CodeOf(err) {
	case api.CodeForbidden, api.CodeNotFound:
		w.stats.Missing = append(w.stats.Missing, path)
		return nil
	}
	if err != nil {
		return err
	}
	return w.mismatch(w.opt.UpTo)
}

// Compare the last tree before fast-import can commit it. List the visible
// root, since a selected folder may be absent at this particular commit.
func (w *walker) verify(ctx context.Context) error {
	found := 0
	for opt := (api.ListOptions{Recursive: true, AsOf: w.opt.UpTo}); ; {
		page, err := w.d.List(ctx, opt)
		if err != nil {
			return err
		}
		if err := w.snapshot(page.Snapshot); err != nil {
			return err
		}
		for _, e := range page.Entries {
			if e.Kind != api.File {
				continue
			}
			p := e.Path
			if w.opt.Part != "" {
				var ok bool
				if p, ok = strings.CutPrefix(p, w.opt.Part+"/"); !ok {
					continue
				}
			}
			if !w.listedName(p, w.opt.UpTo) {
				continue
			}
			n := w.find(e.Path)
			if n == nil || !n.inGit {
				if err := w.missing(ctx, p, e.ID, e.Rev); err != nil {
					return err
				}
			} else {
				if n.cid != e.CID || n.exec != e.Exec {
					return w.mismatch(w.opt.UpTo)
				}
				found++
			}
		}
		if page.Cursor == "" {
			break
		}
		if page.Cursor == opt.Cursor {
			return w.mismatch(w.opt.UpTo)
		}
		opt.Cursor = page.Cursor
	}
	for _, n := range w.ids {
		if n.inGit {
			found--
		}
	}
	if found != 0 {
		return w.mismatch(w.opt.UpTo)
	}
	return nil
}
