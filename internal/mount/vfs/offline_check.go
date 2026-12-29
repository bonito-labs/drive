//go:build unix

package vfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mount/blocks"
	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/mount/readonly"
	"github.com/bonito-labs/drive/internal/names"
)

// OfflineFolder selects a saved path on a drive. IfID optionally guards
// against another folder taking that path.
type OfflineFolder struct {
	DriveID, Path, IfID string
}

// OfflineCheck describes only the saved listing and bytes on disk during the
// check. Seq is the journal cursor. The server and cache may have changed.
type OfflineCheck struct {
	DriveID       string    `json:"drive_id"`
	Epoch         string    `json:"epoch"`
	Seq           int64     `json:"seq"`
	Folder        string    `json:"folder"`
	FolderID      string    `json:"folder_id"`
	Status        string    `json:"status"`
	Verified      int       `json:"verified_files"`
	VerifiedBytes int64     `json:"verified_bytes"`
	Missing       int       `json:"missing_files"`
	Unknown       int       `json:"unknown_files"`
	Incomplete    string    `json:"incomplete,omitempty"`
	Examples      []Problem `json:"examples,omitempty"`
}

// CheckOffline checks one folder of a person's unscoped, closed drive.
// Open, link and Waiting can all write to the state they read.
func CheckOffline(ctx context.Context, dir string, target OfflineFolder) (OfflineCheck, error) {
	var none OfflineCheck
	folder := target.Path
	if folder != "." {
		p, err := names.Clean(folder)
		if err != nil || names.Local(p) {
			return none, errors.New("Choose a relative folder on the drive, or . for its root.")
		}
		folder = p
	}
	if err := readonly.Check(dir, fs.ModeDir); err != nil {
		return none, err
	}
	path := filepath.Join(dir, "lock")
	if err := readonly.Check(path, 0); err != nil {
		return none, err
	}
	lock, err := lockOpened(os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0))
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return none, ErrBusy
	}
	if err != nil {
		return none, err
	}
	defer lock.Close()

	db, err := readonly.Database(filepath.Join(dir, journalFile))
	if err != nil {
		return none, err
	}
	defer db.Close()
	f, meta, err := offlineTree(ctx, db)
	if err != nil {
		return none, err
	}
	prefix, present := meta["prefix"]
	if target.DriveID == "" || target.DriveID != meta["drive"] || !present || prefix != "" || f.root.ID != api.RootID {
		return none, errors.New("The saved listing does not match this drive or scope.")
	}
	seq, err := strconv.ParseInt(meta["seq"], 10, 64)
	if err != nil || seq < 0 || meta["epoch"] == "" {
		return none, errors.New("Cannot identify the saved drive history.")
	}
	check := OfflineCheck{DriveID: target.DriveID, Epoch: meta["epoch"], Seq: seq, Folder: folder}
	if meta["relist"] != "false" {
		check.Incomplete = "The mount needs a fresh listing."
	}
	w := meta[withdrawalsKey]
	if meta[unansweredKey] != "" || w != "" && w != "[]" && w != "null" {
		check.Incomplete = "A change is still waiting for an answer."
	}
	d := f.root
	if folder != "." {
		for part := range strings.SplitSeq(folder, "/") {
			check.folder(f.FS, d)
			d = d.children[fold(part)]
			if d == nil || !d.Folder || !caseless && d.Name != part || f.hidden(d) {
				return none, api.Errorf(api.CodeNotFound, "No such folder in the saved listing: %s.", folder)
			}
		}
		check.Folder = f.path(d)
	}
	check.FolderID = d.ID
	if target.IfID != "" && target.IfID != d.ID {
		return none, api.Errorf(api.CodeStale, "A different folder now has that path.")
	}
	cache := &blocks.Verifier{Dir: filepath.Join(dir, "blocks")}
	if err := readonly.Check(cache.Dir, fs.ModeDir); err != nil {
		return none, err
	}
	defer cache.Close()
	if err := check.walk(ctx, f, d, db, cache, dir); err != nil {
		return none, err
	}
	switch {
	case check.Incomplete != "" || check.Unknown > 0:
		check.Status = "unknown"
	case check.Missing > 0:
		check.Status = "missing"
	default:
		check.Status = "verified"
	}
	return check, nil
}

func (check *OfflineCheck) walk(ctx context.Context, f *offlineIndex, d *node, db *sql.DB, cache *blocks.Verifier, dir string) error {
	selected := make(map[*node]bool)
	stack := []*node{d}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if err := ctx.Err(); err != nil {
			return err
		}
		selected[n] = true
		check.folder(f.FS, n)
		if f.hidden(n) {
			check.Incomplete = "A folder in the listing is hidden by the mount."
			continue
		}
		for _, child := range n.children {
			if child.Folder {
				stack = append(stack, child)
			}
		}
	}
	read, err := db.PrepareContext(ctx, "SELECT node FROM nodes WHERE ino = ?")
	if err != nil {
		return err
	}
	defer read.Close()
	for _, e := range f.entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		p := f.nodes[e.parent]
		// An outgoing move or a hidden delete could make a folder look
		// complete, even empty. Check the last known parent too.
		if e.displaced || e.was != "" && (p == nil || p.ID != e.was) {
			was := f.byID[e.was]
			if was == nil || !was.Folder || !was.shown() && was != f.root || selected[was] {
				check.Incomplete = "The saved listing has unresolved moves or deletions."
			}
		}
		if !selected[p] || f.nodes[e.ino].Folder {
			continue
		}
		var raw []byte
		if err := read.QueryRowContext(ctx, e.ino).Scan(&raw); err != nil {
			return err
		}
		n := new(node)
		if err := json.Unmarshal(raw, &n.rec); err != nil {
			return err
		}
		reason := ""
		missing := false
		switch {
		case f.isDirty(n) || n.Dead != 0 || n.Hold != "" || len(n.Torn) != 0 || n.Sent != "":
			reason = "Pending or incomplete local change."
		case fold(n.Name) == headKey && p.repository("") || n.Private || n.ID == "" || n.Src != n.ID || n.Rev != n.RRev || n.Rev <= 0 || n.Rev > check.Seq ||
			n.CID != n.RCID || n.Size != n.RSize || n.exec() != n.RExec:
			reason = "Cannot confirm the saved revision."
		case n.UnderCut < 0 || n.UnderCut > 0 && n.File == "" || len(n.Parts) != 0:
			reason = "Local changes cover an older file."
		default:
			ok, err := checkFile(ctx, db, cache, dir, n)
			switch {
			case errors.Is(err, errManifest):
				reason = errManifest.Error()
			case err != nil:
				return err
			case !ok:
				reason, missing = "Missing or damaged bytes.", true
			default:
				check.Verified++
				check.VerifiedBytes += n.Size
				continue
			}
		}
		if missing {
			check.Missing++
		} else {
			check.Unknown++
		}
		if len(check.Examples) < 5 {
			check.Examples = append(check.Examples, Problem{f.path(n), reason})
		}
	}
	return ctx.Err()
}

func (check *OfflineCheck) folder(f *FS, n *node) {
	if n != f.root && (!f.placed(n) || n.RRev <= 0 || n.RRev > check.Seq || n.Hold != "" ||
		n.Private || n.Dirty || n.Lost || n.Gone || n.Dead != 0) {
		check.Incomplete = "The folder has unresolved changes."
	}
}

// Keep the folder structure and names, not a live mount node per file.
// Only entries in the selected folders need their full records for hashing.
type offlineIndex struct {
	*FS
	entries []offlineName
}

type offlineName struct {
	ino, parent fsys.Ino
	name, was   string
	displaced   bool
}

// Only the index is needed, never the mount's recovery work or background
// services. Bound the listing before decoding it. Never check a truncated tree.
func offlineTree(ctx context.Context, db *sql.DB) (*offlineIndex, map[string]string, error) {
	var count, size, pairs int64
	err := db.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(length(CAST(node AS BLOB))), 0)
		+ (SELECT coalesce(sum(length(CAST(key AS BLOB)) + length(CAST(value AS BLOB))), 0) FROM meta),
		(SELECT count(*) FROM meta) FROM nodes`).Scan(&count, &size, &pairs)
	if err != nil {
		return nil, nil, err
	}
	if count > 50000 || pairs > 1000 || size > 32<<20 {
		return nil, nil, errors.New("The saved listing is too large for an offline check.")
	}
	bad := errors.New("Cannot verify the structure of the saved listing.")
	var mismatch bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM nodes
		WHERE ino IS NOT json_extract(CAST(node AS TEXT), '$.i'))`).Scan(&mismatch); err != nil {
		return nil, nil, err
	}
	if mismatch {
		return nil, nil, bad
	}
	f := &offlineIndex{
		FS:      &FS{nodes: make(map[fsys.Ino]*node, count), byID: make(map[string]*node, count)},
		entries: make([]offlineName, 0, count),
	}
	file := new(node) // marks an occupied name, without retaining its file
	j := journal{db: db}
	meta, err := j.load(func(r rec) error {
		if r.Ino == 0 || r.Ino >= fsys.LocalBit || f.nodes[r.Ino] != nil || r.ID != "" && f.byID[r.ID] != nil {
			return bad
		}
		n := file
		if r.Folder {
			if r.CID != "" || r.RCID != "" || r.Size != 0 || r.RSize != 0 || r.File != "" {
				return bad
			}
			n = &node{rec: r, children: make(map[string]*node)}
		}
		f.nodes[r.Ino] = n
		if r.ID != "" {
			f.byID[r.ID] = n
		}
		if r.Ino != fsys.Root {
			f.entries = append(f.entries, offlineName{r.Ino, r.Parent, r.Name, r.RParent,
				r.Parent == 0 || r.Gone || r.Dead != 0 || r.ID != "" && (r.RName != r.Name || r.RParent == "")})
		}
		return ctx.Err()
	})
	if err != nil {
		return nil, nil, err
	}
	f.root = f.nodes[fsys.Root]
	if f.root == nil || !f.root.Folder || f.root.Parent != 0 || f.root.Gone || f.root.Dead != 0 || f.root.Private || f.root.Dirty {
		return nil, nil, bad
	}
	seen := 0
	for _, e := range f.entries {
		if e.parent == 0 {
			// Tombstones and shadows have no visible name.
			seen++
			continue
		}
		p := f.nodes[e.parent]
		key := fold(e.name)
		name, err := names.Clean(e.name)
		if err != nil || name != e.name || strings.Contains(e.name, "/") || p == nil || !p.Folder || p.children[key] != nil {
			return nil, nil, bad
		}
		p.children[key] = f.nodes[e.ino]
	}
	// Count every reachable name before accepting any selection. A cycle
	// or a missing ancestor must not silently hide a subtree.
	length := map[*node]int{f.root: -1}
	stack := []*node{f.root}
	for len(stack) > 0 {
		p := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		seen += len(p.children)
		for _, child := range p.children {
			if child.Folder {
				length[child] = length[p] + 1 + len(child.Name)
				stack = append(stack, child)
			}
		}
	}
	if seen != len(f.entries) {
		return nil, nil, bad
	}
	for _, e := range f.entries {
		if length[f.nodes[e.parent]]+1+len(e.name) > names.MaxPath {
			return nil, nil, bad
		}
	}
	return f, meta, nil
}

var errManifest = errors.New("Missing or invalid saved manifest.")

// Unlike a mount, never ask for a missing manifest. Check the entire ordered
// list against the CID before deduplicating any reads.
func savedBlocks(ctx context.Context, db *sql.DB, cid string, size int64) ([]string, error) {
	// Bound the ordered hash list by the drive's 1 TiB file limit.
	if !api.ValidHash(cid) || size < 0 || size > 1<<40 {
		return nil, errManifest
	}
	var hashes []string
	count := api.BlockCount(size)
	switch count {
	case 0:
	case 1:
		return []string{cid}, nil
	default:
		var list string
		err := db.QueryRowContext(ctx, `SELECT blocks FROM manifests WHERE cid = ? AND length(CAST(blocks AS BLOB)) = ?`, cid, count*65-1).Scan(&list)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errManifest
		}
		if err != nil {
			return nil, err
		}
		hashes = strings.SplitN(list, " ", int(count)+1)
		if int64(len(hashes)) != count {
			return nil, errManifest
		}
		for _, hash := range hashes {
			if !api.ValidHash(hash) {
				return nil, errManifest
			}
		}
	}
	if api.ContentID(size, hashes) != cid {
		return nil, errManifest
	}
	return hashes, nil
}

func checkFile(ctx context.Context, db *sql.DB, cache *blocks.Verifier, dir string, n *node) (bool, error) {
	hashes, err := savedBlocks(ctx, db, n.CID, n.Size)
	if err != nil {
		return false, err
	}
	var local *os.File
	var overlay *data
	if n.File != "" {
		// Moving a staged file can give it a new inode. As in loadData,
		// use the recorded basename and fall back to cache if it went away.
		local, err = readonly.File(filepath.Join(dir, "data"), n.File)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	if local != nil {
		defer local.Close()
		info, err := local.Stat()
		if err != nil || info.Size() != n.Size || links(info) != 1 {
			return false, err
		}
		if n.UnderCut > 0 {
			under, err := savedBlocks(ctx, db, n.Under, n.UnderSize)
			if err != nil {
				return false, err
			}
			if n.UnderCut > len(under) || n.UnderCut > len(hashes) {
				return false, errManifest
			}
			overlay = &data{size: n.Size, underSize: n.UnderSize, under: under[:n.UnderCut]}
			overlay.load(n.Here, nil)
		}
	}
	for i, hash := range hashes {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		b := blocks.Block{Hash: hash, Size: api.BlockLen(n.Size, int64(i))}
		var ok bool
		if local != nil && (overlay == nil || overlay.blocks[i].here) {
			ok, err = cache.VerifyAt(local, int64(i)*api.BlockSize, b)
		} else {
			if overlay != nil && overlay.under[i] != hash {
				return false, errManifest
			}
			ok, err = cache.Verify(ctx, b)
		}
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}
