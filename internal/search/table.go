package search

import (
	"context"
	"iter"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

const (
	relist     = 20_000 // more changes than this are not worth replaying
	keepTables = 8
	keepTable  = 30 * time.Minute
)

// table is every live file of one drive, kept in memory and moved on by the
// change feed, because reading 100,000 rows for each search takes too long.
type table struct {
	mu     sync.Mutex
	chunks []*chunk // never changed in place
	seq    int64
	ready  bool
	used   time.Time // guarded by tables.mu
}

type tables struct {
	mu   sync.Mutex
	open map[string]*table
}

func (t *tables) get(key string, now time.Time) *table {
	t.mu.Lock()
	defer t.mu.Unlock()
	one := t.open[key]
	if one == nil {
		if t.open == nil {
			t.open = map[string]*table{}
		}
		one = &table{}
		t.open[key] = one
	}
	one.used = now
	oldest := key
	for k, other := range t.open {
		if now.Sub(other.used) > keepTable {
			delete(t.open, k)
		} else if other.used.Before(t.open[oldest].used) {
			oldest = k
		}
	}
	if len(t.open) > keepTables && oldest != key {
		delete(t.open, oldest)
	}
	return one
}

// TracksListing reports whether the index already tracks this drive.
// A caller may prefer to read a small folder directly until then.
func (x *Index) TracksListing(key string) bool {
	x.tables.mu.Lock()
	defer x.tables.mu.Unlock()
	return x.tables.open[key] != nil
}

// Listing is every live file of a drive after one seq.
type Listing struct {
	Seq    int64
	chunks []*chunk
}

// Listing returns the files of a drive as they are now. key names the drive and
// whole must see all of it: narrow the result with In before a caller sees it.
func (x *Index) Listing(ctx context.Context, key string, whole api.Drive) (Listing, error) {
	t := x.tables.get(key, time.Now())
	t.mu.Lock()
	defer t.mu.Unlock()
	info, err := whole.Info(ctx)
	if err != nil {
		return Listing{}, err
	}
	if t.ready && info.Seq > t.seq {
		if err := t.follow(ctx, whole, info.Seq, x.limits.rows); err != nil {
			t.ready = false
			return Listing{}, err
		}
	}
	// A seq that went back is a restored server.
	if !t.ready || info.Seq < t.seq {
		if err := t.load(ctx, whole, info.Seq, x.limits.rows); err != nil {
			return Listing{}, err
		}
	}
	return Listing{t.seq, t.chunks}, nil
}

// In yields the files in a folder whose path is from or sorts after it.
func (l Listing) In(folder, from string) iter.Seq2[File, error] {
	return func(yield func(File, error) bool) {
		prefix := ""
		if folder != "" {
			prefix = folder + "/"
		}
		for k, i := seek(l.chunks, max(prefix, from)); k < len(l.chunks); k, i = k+1, 0 {
			for c := l.chunks[k]; i < len(c.rows); i++ {
				if f := c.file(i); !strings.HasPrefix(f.Path, prefix) || !yield(f, nil) {
					return
				}
			}
		}
	}
}

func (t *table) load(ctx context.Context, whole api.Drive, seq int64, size int) error {
	t.ready, t.chunks = false, nil
	files, err := listFiles(ctx, whole, seq)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	slices.SortFunc(files, byPath)
	chunks := appendChunks(nil, files, size)
	if err := ctx.Err(); err != nil {
		return err
	}
	t.chunks, t.seq, t.ready = chunks, seq, true
	return nil
}

// A store may read just the fields a search needs. It must give us all files
// at exactly seq, or decline so the ordinary listing can read that version.
type fileLister interface {
	SearchFiles(ctx context.Context, seq int64) (files []File, ok bool, err error)
}

func listFiles(ctx context.Context, whole api.Drive, seq int64) ([]File, error) {
	if seq <= 0 {
		return nil, nil
	}
	if source, ok := whole.(fileLister); ok {
		if files, ready, err := source.SearchFiles(ctx, seq); ready || err != nil {
			return files, err
		}
	}
	var files []File
	opt := api.ListOptions{Recursive: true, AsOf: seq}
	for {
		page, err := whole.List(ctx, opt)
		if err != nil {
			return nil, err
		}
		for _, e := range page.Entries {
			if e.Kind == api.File {
				files = append(files, fileOf(e))
			}
		}
		if opt.Cursor = page.Cursor; opt.Cursor == "" {
			return files, nil
		}
	}
}

func fileOf(e api.Entry) File { return File{e.Path, e.ID, e.CID, e.Rev, e.Size} }

// follow replays the feed up to at least seq. It leaves ready false when a full
// listing is the better way.
func (t *table) follow(ctx context.Context, whole api.Drive, seq int64, size int) error {
	chunks, at, seen := t.chunks, t.seq, 0
	pending := map[string]*File{} // by entry id; nil is gone
	flush := func() {
		if len(pending) == 0 {
			return
		}
		drop := make(map[string]bool, len(pending))
		var add []File
		for id, f := range pending {
			drop[id] = true
			if f != nil {
				add = append(add, *f)
			}
		}
		chunks = edit(chunks, drop, add, size)
		clear(pending)
	}
	for at < seq {
		page, err := whole.Changes(ctx, at, api.MaxPage)
		if err != nil {
			return err
		}
		if seen += len(page.Changes); seen > relist {
			t.ready = false
			return nil
		}
		for _, c := range page.Changes {
			switch {
			case c.Entry.Kind == api.File && (c.Kind == api.OpDelete || c.Entry.Deleted):
				pending[c.Entry.ID] = nil
			case c.Entry.Kind == api.File:
				f := fileOf(c.Entry)
				pending[f.ID] = &f
			case c.Kind == api.OpMkdir:
			case c.Kind == api.OpMove, c.Kind == api.OpDelete:
				flush()
				from := c.From
				if c.Kind == api.OpDelete {
					from = c.Entry.Path
				}
				files := under(chunks, from)
				drop := make(map[string]bool, len(files))
				for _, f := range files {
					drop[f.ID] = true
				}
				if c.Kind == api.OpDelete {
					files = nil
				}
				for i := range files {
					files[i].Path = c.Entry.Path + files[i].Path[len(from):]
				}
				chunks = edit(chunks, drop, files, size)
			default: // a folder came back, with files the feed does not name
				t.ready = false
				return nil
			}
		}
		if page.Next <= at {
			break
		}
		at = page.Next
	}
	flush()
	t.chunks, t.seq = chunks, at
	return nil
}
