package vfs

import "time"

// ReusedName identifies two different saved entries. Their histories alone
// cannot tell whether the writer meant to create a new file.
type ReusedName struct {
	Path     string `json:"path"`
	Moved    string `json:"moved"`
	ID       string `json:"id"`
	Rev      int64  `json:"rev"`
	MovedID  string `json:"moved_id"`
	MovedRev int64  `json:"moved_rev"`
}

// nameReuse belongs to the local file created at the vacated name.
type nameReuse struct {
	MovedID  string `json:"id"`
	Epoch    string `json:"epoch"`
	Original string `json:"original"`          // contents at the old name before the move
	Pending  int64  `json:"pending,omitempty"` // move time, cleared when the moved file changes
}

func (r *nameReuse) edited(moved *node) bool {
	at := stamp(r.Pending)
	return r.Pending == 0 || moved != nil && moved.RCID != r.Original && !moved.came.Before(at) && moved.came.Sub(at) < raceWindow
}

// A temporary file may already have an ID when renamed into place.
func (f *FS) trackReusedName(n *node, key place, now time.Time) {
	was, ok := f.left[key]
	if !ok || was.cid == "" || n.Folder || was.ino == n.Ino || now.Sub(was.at) >= raceWindow || n.ID != "" && n.Mine < was.at.UnixNano() {
		return
	}
	moved := f.nodes[was.ino]
	if moved == nil || !moved.landed || moved.ID == "" || moved.ID == n.ID {
		return
	}
	// The save itself records the pair, even if nobody asks for status.
	n.Reuse = &nameReuse{MovedID: moved.ID, Epoch: f.info.Epoch, Original: was.cid, Pending: was.at.UnixNano()}
	if n.Reuse.edited(moved) {
		n.Reuse.Pending = 0
	}
}

// The moved file's edit can arrive after the local save. Keep that evidence
// at housekeeping and shutdown. Asking for status never changes the journal.
func (f *FS) confirmReuse(n *node, now time.Time) {
	r := n.Reuse
	if !n.shown() {
		return
	}
	switch {
	case r.Epoch != f.info.Epoch:
		n.Reuse = nil
	case r.Pending == 0:
		return
	case r.edited(f.byID[r.MovedID]):
		r.Pending = 0
	case now.Sub(stamp(r.Pending)) >= raceWindow:
		n.Reuse = nil
	default:
		return
	}
	f.save(n)
}

func (f *FS) reusedName(n *node) (ReusedName, bool) {
	r := n.Reuse
	moved := f.byID[r.MovedID]
	if r.Epoch != f.info.Epoch || moved == nil || moved == n || !r.edited(moved) ||
		r.Original == "" || n.RCID == r.Original || moved.RCID == r.Original ||
		n.RCID == moved.RCID || n.CopyOf != "" || moved.CopyOf != "" ||
		!f.placed(n) || !f.placed(moved) || !f.reachable(n) || !f.reachable(moved) {
		return ReusedName{}, false
	}
	return ReusedName{Path: f.path(n), ID: n.ID, Rev: n.RRev,
		Moved: f.path(moved), MovedID: moved.ID, MovedRev: moved.RRev}, true
}
