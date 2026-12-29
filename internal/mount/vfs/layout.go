package vfs

import (
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// Git takes a folder for a repository when HEAD stands next to objects and refs,
// or next to commondir, and then runs programs that the config in it names. Many
// shell prompts run git in every folder. So HEAD is not shown in such a folder,
// and nobody can make one here. On the drive nothing changes.

const headKey = "head"

// repository says whether git takes d for one, once the names in more are there.
func (d *node) repository(more string) bool {
	has := func(key string) bool { return d.children[key] != nil || more == key }
	return has(headKey) && (has("commondir") || has("objects") && has("refs"))
}

// hidden is the HEAD of a folder that git would take for a repository.
func (f *FS) hidden(n *node) bool {
	if len(n.Name) != len(headKey) || fold(n.Name) != headKey {
		return false
	}
	d := f.nodes[n.Parent]
	return d != nil && d.children[headKey] == n && d.repository("")
}

// headless refuses a name that would make a repository of d.
func (f *FS) headless(d *node, name string) error {
	key := fold(name)
	if d == nil || f.nodes[d.Ino] != d || localName(name) {
		return nil
	}
	if d.repository(key) && (key == headKey || !d.repository("")) {
		f.opt.Log("did not make %s: git would take %s for a repository. Keep repositories outside the drive", strings.TrimPrefix(f.path(d)+"/"+name, "/"), f.path(d))
		return syscall.EPERM
	}
	return nil
}

// laid notes that a name came to d or left it.
func (f *FS) laid(d *node, key string, now time.Time) {
	switch key {
	case headKey:
		if n := d.children[key]; n != nil {
			f.heads[n.Ino] = n
		}
	case "objects", "refs", "commondir":
		if n := d.children[headKey]; n != nil {
			n.touch(now)
			f.event(fsys.Event{Ino: d.Ino})
			f.event(fsys.Event{Parent: d.Ino, Name: n.Name})
		}
	}
}

// headsHidden lists what is on the drive and not shown here.
func (f *FS) headsHidden() (out []string) {
	for ino, n := range f.heads {
		switch {
		case f.nodes[ino] != n || fold(n.Name) != headKey:
			delete(f.heads, ino)
		case f.reachable(n) && f.hidden(n):
			out = append(out, f.path(n))
		}
	}
	slices.Sort(out)
	return out
}
