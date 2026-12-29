package blocks

import (
	"cmp"
	"database/sql"
	"encoding/hex"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const (
	packed   = 64 << 10 // blocks up to this size are kept together in one file
	packFile = "small.db"
	packWait = 100 * time.Millisecond
	packRoom = 16 << 20 // bytes that wait to be written
)

// pack keeps small blocks in one database, because a disk takes far longer to
// make a file than to write a few kilobytes. What a crash loses is fetched again.
type pack struct {
	db   *sql.DB
	last int64 // number of the newest block
	tick int64 // newest touch in Unix nanoseconds

	mu      sync.Mutex
	cond    sync.Cond
	blocks  map[string]packBlock // to write
	writing map[string]packBlock
	bytes   int // in both
	gone    []*entry
	touched map[string]int64
	closed  bool
	done    chan struct{}
}

type packBlock struct {
	at   int64
	data []byte
	when int64
}

func openPack(dir string) (*pack, []*entry, error) {
	path := filepath.Join(dir, packFile)
	p, found, err := tryPack(path)
	if err != nil {
		for _, end := range []string{"", "-wal", "-shm"} {
			os.Remove(path + end)
		}
		p, found, err = tryPack(path)
	}
	return p, found, err
}

func tryPack(path string) (*pack, []*entry, error) {
	name := (&url.URL{Scheme: "file", OmitHost: true, Path: filepath.ToSlash(path)}).String()
	db, err := sql.Open("sqlite", name+"?_pragma=page_size(8192)&_pragma=journal_mode(wal)&_pragma=synchronous(off)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	p := &pack{db: db, blocks: map[string]packBlock{}, touched: map[string]int64{}, done: make(chan struct{})}
	p.cond.L = &p.mu
	found, err := p.load()
	if err != nil {
		db.Close()
		return nil, nil, err
	}
	go p.run()
	return p, found, nil
}

func (p *pack) load() ([]*entry, error) {
	if _, err := p.db.Exec(`
		CREATE TABLE IF NOT EXISTS blocks (n INTEGER PRIMARY KEY, data BLOB NOT NULL);
		CREATE TABLE IF NOT EXISTS names (hash BLOB PRIMARY KEY, n INTEGER NOT NULL, size INTEGER NOT NULL, touched INTEGER NOT NULL) WITHOUT ROWID;`); err != nil {
		return nil, err
	}
	rows, err := p.db.Query(`SELECT hash, n, size, touched FROM names`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []*entry
	for rows.Next() {
		var hash []byte
		var touched int64
		e := &entry{}
		if err := rows.Scan(&hash, &e.at, &e.size, &touched); err != nil {
			return nil, err
		}
		e.hash, e.touched = hex.EncodeToString(hash), time.Unix(0, touched)
		p.last = max(p.last, e.at)
		p.tick = max(p.tick, touched)
		found = append(found, e)
	}
	return found, rows.Err()
}

// stamp preserves eviction order across reopens even when several writes
// and touches share a clock tick. The caller holds p.mu.
func (p *pack) stamp(at time.Time) int64 {
	p.tick = max(at.UnixNano(), p.tick+1)
	return p.tick
}

// put takes a block to write soon, and waits only while too many wait. It
// returns the block's number.
func (p *pack) put(hash string, data []byte) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	for p.bytes > packRoom && !p.closed {
		p.cond.Wait()
	}
	p.last++
	delete(p.touched, hash) // an earlier touch must not age a reinserted block
	p.bytes -= len(p.blocks[hash].data)
	p.blocks[hash] = packBlock{p.last, data, p.stamp(time.Now())}
	p.bytes += len(data)
	p.cond.Broadcast()
	return p.last
}

func (p *pack) get(e *entry) []byte {
	p.mu.Lock()
	for _, waiting := range []map[string]packBlock{p.blocks, p.writing} {
		if b, ok := waiting[e.hash]; ok && b.at == e.at {
			p.mu.Unlock()
			return b.data
		}
	}
	p.mu.Unlock()
	var data []byte
	if p.db.QueryRow(`SELECT data FROM blocks WHERE n = ?`, e.at).Scan(&data) != nil {
		return nil
	}
	return data
}

func (p *pack) remove(e *entry) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gone = append(p.gone, e)
	p.cond.Broadcast()
}

func (p *pack) touch(hash string, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.touched[hash] = p.stamp(at)
	p.cond.Broadcast()
}

func (p *pack) run() {
	defer close(p.done)
	p.mu.Lock()
	defer p.mu.Unlock()
	for {
		for len(p.blocks)+len(p.gone)+len(p.touched) == 0 {
			if p.closed {
				return
			}
			p.cond.Wait()
		}
		if !p.closed && p.bytes < packRoom/4 {
			p.mu.Unlock()
			time.Sleep(packWait) // more follow
			p.mu.Lock()
		}
		gone, touched := p.gone, p.touched
		p.writing, p.blocks, p.gone, p.touched = p.blocks, map[string]packBlock{}, nil, map[string]int64{}
		p.mu.Unlock()
		p.write(p.writing, gone, touched) // A block that is not written is fetched again.
		p.mu.Lock()
		for _, b := range p.writing {
			p.bytes -= len(b.data)
		}
		p.writing = nil
		p.cond.Broadcast()
	}
}

func (p *pack) write(blocks map[string]packBlock, gone []*entry, touched map[string]int64) error {
	tx, err := p.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	do := func(query string) func(args ...any) {
		var stmt *sql.Stmt
		return func(args ...any) {
			if stmt == nil && err == nil {
				stmt, err = tx.Prepare(query)
			}
			if err == nil {
				_, err = stmt.Exec(args...)
			}
		}
	}
	keep := do(`INSERT INTO blocks (n, data) VALUES (?, ?)`)
	name := do(`INSERT OR REPLACE INTO names (hash, n, size, touched) VALUES (?, ?, ?, ?)`)
	touch := do(`UPDATE names SET touched = ? WHERE hash = ?`)
	drop := do(`DELETE FROM blocks WHERE n = ?`)
	unname := do(`DELETE FROM names WHERE hash = ? AND n = ?`)
	// In the order they came, which is the order of the next search.
	order := slices.SortedFunc(maps.Keys(blocks), func(a, b string) int { return cmp.Compare(blocks[a].at, blocks[b].at) })
	for _, hash := range order {
		b := blocks[hash]
		keep(b.at, b.data)
		name(key(hash), b.at, len(b.data), b.when)
	}
	for hash, at := range touched {
		touch(at, key(hash))
	}
	for _, e := range gone {
		drop(e.at)
		unname(key(e.hash), e.at)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func key(hash string) []byte {
	b, _ := hex.DecodeString(hash)
	return b
}

func (p *pack) close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.cond.Broadcast()
	<-p.done
	return p.db.Close()
}
