package store

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// gone lists what was at path when it went away, the last first. What went with
// a folder is still in it, so it is looked up there by name.
func (a access) gone(drive int64, path string, limit int) ([]api.Gone, error) {
	found := []api.Gone{}
	// A folder reader can have seen a different path from the indexed
	// one. Collect all matching ancestors in one pass for that reader.
	var visible map[string][]node
	if a.folder != "" {
		visible = make(map[string][]node)
		if err := a.trash(api.ListOptions{}, nil, func(n node, _ string, seen bool) (bool, error) {
			if seen && names.Within(path, n.Path) {
				visible[n.Path] = append(visible[n.Path], n)
			}
			return true, nil
		}); err != nil {
			return nil, err
		}
	}
	for at := len(path); at > 0; at = strings.LastIndexByte(path[:at], '/') {
		tops := visible[path[:at]]
		if visible == nil {
			if err := a.trash(api.ListOptions{Cursor: path[:at]}, nil, func(n node, _ string, seen bool) (bool, error) {
				if n.Path != path[:at] {
					return false, nil
				}
				if seen {
					tops = append(tops, n)
				}
				return true, nil
			}); err != nil {
				return nil, err
			}
		}
		for _, top := range tops {
			n, ok, with := top, true, ""
			if at < len(path) {
				with = top.Path
				for name := range strings.SplitSeq(path[at+1:], "/") {
					var err error
					if n, ok, err = a.tree.named(n.ID, name); err != nil {
						return nil, err
					} else if !ok {
						break
					}
				}
			}
			if ok {
				var err error
				if ok, err = a.has(n.ID, path, top.Rev); err != nil {
					return nil, err
				}
			}
			if !ok {
				continue
			}
			n.Path, n.Deleted = path, true
			if err := a.veil(&n.Entry); err != nil {
				return nil, err
			}
			found = append(found, api.Gone{Entry: n.Entry, Seq: top.Rev, By: top.Actor, With: with})
		}
	}
	slices.SortFunc(found, func(x, y api.Gone) int {
		return cmp.Or(cmp.Compare(y.Seq, x.Seq), cmp.Compare(x.Entry.ID, y.Entry.ID))
	})
	found = found[:min(limit, len(found))]
	for i := range found {
		in, err := a.tree.q.driveAt(drive, found[i].Seq)
		if err != nil {
			return nil, err
		}
		var when int64
		if _, err := a.tree.q.get(`SELECT time FROM commits WHERE drive = ? AND seq = ?`, []any{in, found[i].Seq}, &when); err != nil {
			return nil, err
		}
		found[i].Time = time.Unix(0, when).UTC()
	}
	return found, nil
}
