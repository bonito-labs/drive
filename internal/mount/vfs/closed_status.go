package vfs

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/mount/fsys"
	sqlitevfs "modernc.org/sqlite/vfs"
)

// WaitingStatus describes the changes left in a closed mount. A problem is
// what the journal recorded, not an answer from the server today.
type WaitingStatus struct {
	Unsent, Cut []string
	Problems    []JournalProblem
}

// JournalProblem identifies one unsent change that needs attention.
type JournalProblem struct {
	Problem
	Reason string `json:"reason"`
}

// InspectWaiting reads a single snapshot, without opening the mount, creating
// tables or checkpointing its journal. Like Waiting it fails with ErrBusy.
func InspectWaiting(dir string) (WaitingStatus, error) {
	var empty WaitingStatus
	if _, err := os.Stat(filepath.Join(dir, journalFile)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return empty, nil
		}
		return empty, err
	}
	name := filepath.Join(dir, "lock")
	lock, err := lockOpened(os.Open(name))
	if err == nil {
		defer lock.Close()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return empty, ErrBusy
	}

	// mode=ro alone can create -wal and -shm. An immutable connection
	// ignores the WAL, so read a surviving WAL with an in-memory index.
	option := "immutable=1"
	if _, err := os.Stat(filepath.Join(dir, journalFile+"-wal")); err == nil {
		option = "_pragma=locking_mode(exclusive)"
	} else if !errors.Is(err, fs.ErrNotExist) {
		return empty, err
	}
	id, ro, err := sqlitevfs.New(os.DirFS(dir))
	if err != nil {
		return empty, err
	}
	defer ro.Close()
	db, err := sql.Open("sqlite", "file:"+journalFile+"?mode=ro&vfs="+id+"&"+option)
	if err != nil {
		return empty, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	f := &FS{nodes: map[fsys.Ino]*node{}, byID: map[string]*node{}, dead: map[fsys.Ino]*node{}}
	meta, err := (&journal{db: db}).load(f.restore)
	if err != nil {
		return empty, err
	}
	if lock == nil {
		// A copied journal can lack a lock. Discard the snapshot if a
		// mount created one during the read.
		if _, err := os.Stat(name); !errors.Is(err, fs.ErrNotExist) {
			return empty, ErrBusy
		}
	}
	f.prefix = meta["prefix"]
	f.flight = loadUnanswered(meta)
	f.loadWithdrawals(meta)
	return f.waiting(true), nil
}

func (f *FS) waiting(details bool) (s WaitingStatus) {
	for _, n := range f.nodes {
		if !f.isDirty(n) || f.heldBy(n) != "" {
			continue
		}
		p := f.label(n)
		s.Unsent = append(s.Unsent, p)
		if len(n.Torn) > 0 {
			s.Cut = append(s.Cut, p)
		}
		if details {
			if reason, message := f.journalProblem(n); reason != "" {
				s.Problems = append(s.Problems, JournalProblem{Problem{p, message}, reason})
			}
		}
	}
	for _, g := range f.pendingDeletes() {
		s.Unsent = append(s.Unsent, g.Path)
	}
	for _, h := range f.withdrawals {
		s.Unsent = append(s.Unsent, h.Path)
		if details {
			s.Problems = append(s.Problems, JournalProblem{Problem{h.Path, "Bonito still needs to check whether an earlier save was withdrawn."}, "withdrawal"})
		}
	}
	slices.Sort(s.Unsent)
	slices.Sort(s.Cut)
	slices.SortFunc(s.Problems, func(a, b JournalProblem) int { return strings.Compare(a.Path, b.Path) })
	return s
}

const lastApproval = "Last seen waiting for approval. The decision may have changed."

func (f *FS) journalProblem(n *node) (reason, message string) {
	switch {
	case len(n.Torn) > 0:
		return "incomplete", tornWords
	case n.Hold == saidNo && n.Folder:
		return "refused", "A person refused this folder change. It is only on this computer. To ask again, rename the folder or save a new file in it."
	case n.Hold == saidNo:
		return "refused", saidNoWords
	case n.Hold == keptAfterDelete:
		return "deleted_after_save", n.deletedMessage()
	case n.Hold != "":
		return "approval_requested", lastApproval
	}
	if p := f.blockingFolder(n); p != nil {
		return "blocked_by_folder", "Waiting for the folder change at " + f.label(p) + "."
	}
	return "", ""
}

// Like steps, only new paths depend on their parents being in place. An
// existing file can still be edited by ID under a refused folder move.
func (f *FS) blockingFolder(n *node) *node {
	if n.Gone || n.Lost || !n.shown() || f.placed(n) {
		return nil
	}
	for p := f.nodes[n.Parent]; p != nil && p != f.root; p = f.nodes[p.Parent] {
		if p.Hold != "" && !p.Gone && !f.placed(p) {
			return p
		}
	}
	return nil
}
