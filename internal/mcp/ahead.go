package mcp

import (
	"slices"
	"sync"
	"sync/atomic"

	"github.com/bonito-labs/drive/internal/api"
)

const (
	maxLookups = 8                                // paths looked up at the same time
	maxTexts   = api.MaxReadBytes / api.MaxInline // small files that fit in one answer
)

type lookup struct {
	path   string
	needed bool // the change fails without it
	edited bool
	done   bool
	entry  api.Entry
	err    error
}

// last reports whether no change after this one is reached.
func (l *lookup) last() bool {
	return l.err != nil && (l.needed || api.CodeOf(l.err) != api.CodeNotFound)
}

// lookAhead looks up the paths of all the changes together. What it finds,
// errors included, waits for its change, so the order of the answers does not
// matter.
func (b *batch) lookAhead() {
	b.looked = map[string]*lookup{}
	var all []*lookup
	var done []api.Op
	look := func(p string, needed, edited bool) {
		if p = originalPath(p, done); p == "" {
			return
		}
		l := b.looked[p]
		if l == nil {
			l = &lookup{path: p, needed: needed}
			b.looked[p], all = l, append(all, l)
		}
		l.edited = l.edited || edited
	}
	for _, item := range b.items {
		p, err := drivePath(item.Path)
		if err != nil || p == "" {
			break // nothing after it is reached
		}
		look(p, item.Action != "write", item.Action == "edit")
		switch item.Action {
		case "move":
			if to, err := moveTarget(p, item.To); err == nil {
				look(to, false, false)
				done = append(done, api.Op{Kind: api.OpMove, Path: p, To: to})
			}
		case "delete":
			done = append(done, api.Op{Kind: api.OpDelete, Path: p})
		}
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(maxLookups, len(all)) {
		wg.Go(func() {
			for i := next.Add(1) - 1; i < int64(len(all)); i = next.Add(1) - 1 {
				l := all[i]
				l.entry, l.err = b.d.Stat(b, l.path)
				l.done = true
				if l.last() {
					next.Store(int64(len(all)))
				}
			}
		})
	}
	wg.Wait()
	for _, l := range all {
		if l.last() {
			if api.CodeOf(l.err) == api.CodeUnavailable {
				b.down = l.err
			}
			break
		}
		if e := l.entry; l.edited && l.err == nil && e.Kind == api.File && e.Size > 0 && e.Size <= api.MaxInline {
			b.unread = append(b.unread, e.CID)
		}
	}
}

func (b *batch) stat(p string) (api.Entry, error) {
	if b.looked == nil && !b.near {
		b.lookAhead()
	}
	if l := b.looked[p]; l != nil && l.done {
		return l.entry, l.err
	}
	if b.down != nil {
		return api.Entry{}, b.down
	}
	return b.d.Stat(b, p)
}

// read returns the content of a file to edit. Small files come together with
// those edited next: one block's hash is also the content ID of the file.
func (b *batch) read(e api.Entry) ([]byte, error) {
	if b.down != nil {
		return nil, b.down
	}
	if _, ok := b.small[e.CID]; !ok {
		if i := slices.Index(b.unread, e.CID); i >= 0 {
			ask := b.unread[i:min(i+maxTexts, len(b.unread))]
			b.unread, b.small = b.unread[i+len(ask):], map[string][]byte{}
			if len(ask) > 1 {
				got, err := api.ReadBlocks(b, b.d, ask)
				if err != nil && api.CodeOf(err) == api.CodeUnavailable {
					return nil, err
				}
				// ReadFile asks again for what is missing and says what is wrong.
				for i := range min(len(got), len(ask)) {
					b.small[ask[i]] = got[i]
				}
			}
		}
	}
	if data := b.small[e.CID]; data != nil && api.HashBlock(data) == e.CID {
		return data, nil
	}
	_, data, err := api.ReadFile(b, b.d, e.ID, e.Rev, maxEdit)
	return data, err
}
