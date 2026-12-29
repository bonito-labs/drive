package store

import (
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// madeLately is how long a new file can be deleted by the token that made it
// without a person. Programs make and delete journals and lock files all day,
// and nothing of anyone else is lost with them.
const madeLately = time.Hour

const maxMade = 100_000

// ownDeletes is how many of its new files a person's device can delete like that
// within madeLately. A mounted folder, an import and every agent that works in
// the folder share that token, so new files there can be someone's work.
const ownDeletes = 200

type madeID struct {
	drive int64
	file  string
}

type madeFile struct {
	token string
	at    time.Time
	rev   int64  // of the last change, which the token made itself
	in    string // the folder it is in since then
}

// madeFiles is in memory only: after a restart, deletes count as they did before.
type madeFiles struct {
	mu    sync.Mutex
	files map[madeID]madeFile
	swept time.Time
	went  map[string][]went // by token
}

// went is how many files a commit deleted that were not counted.
type went struct {
	at    time.Time
	files int
}

// lately is how many files a token deleted uncounted since then.
func (m *madeFiles) lately(token string, since time.Time) (files int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, w := range m.went[token] {
		if w.at.After(since) {
			files += w.files
		}
	}
	return files
}

func (m *madeFiles) uncounted(token string, now time.Time, files int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.went == nil {
		m.went = map[string][]went{}
	}
	since := now.Add(-madeLately)
	m.went[token] = append(slices.DeleteFunc(m.went[token], func(w went) bool { return !w.at.After(since) }), went{now, files})
}

func (m *madeFiles) get(id madeID) (madeFile, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.files[id]
	return f, ok
}

func (m *madeFiles) add(notes map[madeID]madeFile, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.files == nil {
		m.files = map[madeID]madeFile{}
	}
	if now.Sub(m.swept) > madeLately/4 {
		m.swept = now
		maps.DeleteFunc(m.files, func(_ madeID, f madeFile) bool { return now.Sub(f.at) >= madeLately })
	}
	for id, f := range notes {
		if _, ok := m.files[id]; ok || len(m.files) < maxMade {
			m.files[id] = f
		}
	}
}

// others returns the files of a drive that other tokens made lately.
func (m *madeFiles) others(drive int64, token string) map[madeID]madeFile {
	m.mu.Lock()
	defer m.mu.Unlock()
	found := map[madeID]madeFile{}
	for id, f := range m.files {
		if id.drive == drive && f.token != token {
			found[id] = f
		}
	}
	return found
}

func (m *madeFiles) forget(ids []madeID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range ids {
		delete(m.files, id)
	}
}

// touchMade forgets the new files of others in each folder that a commit moves
// or brings back, since whoever does that wants to keep what is in it. It looks
// up the folders above those files, and not all that is in the moved one.
func (c *commit) touchMade() error {
	inside := map[string]bool{api.RootID: false}
	for _, r := range c.log {
		if r.n.Kind == api.Folder && r.prev != 0 && !r.n.Deleted {
			inside[r.n.ID] = true
		}
	}
	if len(inside) == 1 {
		return nil
	}
	var touched []madeID
	for id, f := range c.s.made.others(c.drive, c.holder) {
		var way []string
		folder := f.in
		for {
			if _, known := inside[folder]; known {
				break
			}
			way = append(way, folder)
			n, _, err := c.tree.stored(folder)
			if err != nil {
				return err
			}
			folder = n.Parent
			if folder == "" {
				folder = api.RootID
			}
		}
		for _, one := range way {
			inside[one] = inside[folder]
		}
		if inside[folder] {
			touched = append(touched, id)
		}
	}
	c.s.made.forget(touched) // at once: if this commit fails, they only count
	return nil
}

// noteMade remembers the files that a commit makes, and that their maker changed
// them last. A file whose content the drive had in another one is a copy, and is
// not remembered. It is called before the commit records its own blocks.
func (c *commit) noteMade() error {
	if c.drive <= 0 {
		return nil
	}
	if err := c.touchMade(); err != nil || c.accepted != nil {
		return err
	}
	notes, done := map[madeID]madeFile{}, map[string]bool{}
	for _, r := range slices.Backward(c.log) {
		if done[r.n.ID] || r.n.Kind != api.File {
			continue
		}
		done[r.n.ID] = true
		id := madeID{c.drive, r.n.ID}
		if r.prev != 0 {
			if f, ok := c.s.made.get(id); ok && f.token == c.holder && f.rev == r.prev {
				f.rev, f.in = c.seq, r.n.Parent
				notes[id] = f
			}
			continue
		}
		copied, err := c.copied(r.n)
		if err != nil {
			return err
		}
		if !copied && r.n.CopyOf == "" {
			notes[id] = madeFile{c.holder, c.now, c.seq, r.n.Parent}
		}
	}
	if len(notes) == 0 {
		return nil
	}
	made, now := &c.s.made, c.now
	c.t.onCommit(func() { made.add(notes, now) })
	return nil
}

// copied reports whether other files of the drive have all the content of n.
func (c *commit) copied(n node) (bool, error) {
	blocks, err := c.blocksOf(n)
	if err != nil {
		return false, err
	}
	for _, hash := range blocks {
		var one int
		if ok, err := c.t.get(`SELECT 1 FROM uses u JOIN blocks b ON b.n = u.block WHERE b.hash = ? AND u.drive = ? AND u.id <> ? LIMIT 1`,
			[]any{raw(hash), c.drive, n.ID}, &one); err != nil || !ok {
			return false, err
		}
	}
	return len(blocks) > 0, nil
}

// counted returns the deleted files that a person has a say about: all but those
// that this token made lately and nobody else changed, moved or brought back. For a person's device that
// ends at ownDeletes, and then all of them count.
func (c *commit) counted() ([]node, error) {
	var counted []node
	for _, f := range c.gone {
		m, ok := c.s.made.get(madeID{c.drive, f.ID})
		if ok && m.token == c.holder && c.now.Sub(m.at) < madeLately {
			old, _, err := c.tree.stored(f.ID)
			if err != nil {
				return nil, err
			}
			if old.Rev == m.rev {
				continue
			}
		}
		counted = append(counted, f)
	}
	if own := len(c.gone) - len(counted); own > 0 && c.actor.Kind == api.DeviceToken &&
		c.s.made.lately(c.holder, c.now.Add(-madeLately))+own > ownDeletes {
		return c.gone, nil
	}
	return counted, nil
}

// goAhead notes what a commit that nobody is asked about deletes uncounted.
func (c *commit) goAhead(counted int) {
	if own := len(c.gone) - counted; own > 0 && c.actor.Kind == api.DeviceToken {
		made, token, now := &c.s.made, c.holder, c.now
		c.t.onCommit(func() { made.uncounted(token, now, own) })
	}
}
