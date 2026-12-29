package search

import (
	"crypto/sha256"
	"sync"
)

const (
	maxRecentFilters  = 4
	maxRecentSegments = 64
	maxRecentWords    = (1 << 20) / 8 // 1 MiB of bitsets across all filters
)

// Each state owns its filters, so a write or merge leaves the old ones behind.
type recentFilters struct {
	mu  sync.Mutex
	all [maxRecentFilters]*recentFilter // most recently used first
}

// Share only the read-only bitsets, never the time or counts of unknown files.
type recentFilter struct {
	key   [sha256.Size]byte
	may   []bitset
	words int
}

// The compiled expression includes literal quoting and case folding.
// Keep its digest so an abandoned search leaves no pattern behind.
func (p *pattern) filterKey() [sha256.Size]byte {
	return sha256.Sum256([]byte(p.re.String()))
}

func (r *recentFilters) get(key [sha256.Size]byte) *recentFilter {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, f := range r.all {
		if f != nil && f.key == key {
			copy(r.all[1:], r.all[:i])
			r.all[0] = f
			return f
		}
	}
	return nil
}

func (x *Index) pageFilter(p *pattern, cursor string) (*filter, error) {
	if x != nil && cursor != "" && !p.need.open() {
		st := x.cur.Load()
		if r := st.recent.get(p.filterKey()); r != nil {
			return &filter{state: st, may: r.may, now: x.now(), recent: r}, nil
		}
	}
	return x.filter(p.need)
}

func (f *filter) endPage(p *pattern, more bool) {
	if f == nil {
		return
	}
	r := &f.state.recent
	if !more {
		if f.recent != nil {
			// A newer page may have replaced this entry, even for the same key.
			r.mu.Lock()
			for i, old := range r.all {
				if old == f.recent {
					r.all[i] = nil
				}
			}
			r.mu.Unlock()
		}
		return
	}
	if f.recent != nil || f.failed || p.need.open() || len(f.may) == 0 || cap(f.may) > maxRecentSegments {
		return
	}
	left := maxRecentWords
	for _, set := range f.may {
		if cap(set) > left {
			return
		}
		left -= cap(set)
	}

	// Keep the other recent filters that still fit.
	key := p.filterKey()
	var keep [maxRecentFilters]*recentFilter
	keep[0] = &recentFilter{key, f.may, maxRecentWords - left}
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 1
	for _, old := range r.all {
		if old != nil && old.key != key && old.words <= left && n < len(keep) {
			keep[n] = old
			n++
			left -= old.words
		}
	}
	r.all = keep
}
