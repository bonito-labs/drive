package store

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"math/bits"
	"os"
	"sync"
	"sync/atomic"
)

// pageSet is which pages of the database a follower does not have. all stands
// for every page, which is what is said whenever there is doubt.
type pageSet struct {
	all  bool
	bits []uint64
}

func (p *pageSet) add(pgno uint32) {
	if p.all || pgno == 0 || pgno > maxPages {
		return
	}
	i := int((pgno - 1) / 64)
	if i >= len(p.bits) {
		p.bits = append(p.bits, make([]uint64, i+1-len(p.bits))...)
	}
	p.bits[i] |= 1 << ((pgno - 1) % 64)
}

func (p *pageSet) merge(o pageSet) {
	if p.all || o.all {
		*p = pageSet{all: true}
		return
	}
	if len(o.bits) > len(p.bits) {
		p.bits, o.bits = o.bits, p.bits
	}
	for i, b := range o.bits {
		p.bits[i] |= b
	}
}

func (p *pageSet) empty() bool { return !p.all && len(p.bits) == 0 }

// each calls fn for the pages up to last, in order.
func (p *pageSet) each(last uint32, fn func(uint32) error) error {
	if p.all {
		for pgno := uint32(1); pgno <= last; pgno++ {
			if err := fn(pgno); err != nil {
				return err
			}
		}
		return nil
	}
	for i, word := range p.bits {
		for ; word != 0; word &= word - 1 {
			pgno := uint32(i*64+bits.TrailingZeros64(word)) + 1
			if pgno > last {
				return nil
			}
			if err := fn(pgno); err != nil {
				return err
			}
		}
	}
	return nil
}

type subscriber struct {
	set  pageSet
	wake chan struct{}
}

// tracker follows the write-ahead log while somebody copies the database. All
// but join and leave happens on the writer.
type tracker struct {
	on   atomic.Bool
	mu   sync.Mutex
	subs map[*subscriber]bool

	version int64 // PRAGMA data_version, which other connections move
	changes int64 // total_changes() before the running transaction
	at      walPos
}

// walPos is the end of the last transaction that was read from the log.
type walPos struct {
	known  bool
	salt   [8]byte
	offset int64
	sum    [2]uint32
}

func (t *tracker) mark(set pageSet) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for sub := range t.subs {
		sub.set.merge(set)
		select {
		case sub.wake <- struct{}{}:
		default:
		}
	}
}

// lose gives up knowing what changed.
func (t *tracker) lose() {
	if t.on.Load() {
		t.at = walPos{}
		t.mark(pageSet{all: true})
	}
}

// before runs while the writer holds the database, before it changes anything.
func (t *tracker) before(q *conn) error {
	if !t.on.Load() {
		return nil
	}
	var version int64
	if _, err := q.get(`PRAGMA data_version`, nil, &version); err != nil {
		return err
	}
	if version != t.version {
		t.version = version
		t.lose()
	}
	_, err := q.get(`SELECT total_changes()`, nil, &t.changes)
	return err
}

// countBatch is in every transaction of a followed database. It makes sure that
// the log ends with our own frames when it is read, and a follower notices a
// database that was set back to an earlier time.
const countBatch = `INSERT INTO meta (key, value) VALUES ('copied', 1) ON CONFLICT (key) DO UPDATE SET value = value + 1`

// count reports whether the running transaction of a followed database wrote,
// and notes it in the database then.
func (t *tracker) count(q *conn) (wrote bool, err error) {
	if !t.on.Load() {
		return false, nil
	}
	var now int64
	if _, err := q.get(`SELECT total_changes()`, nil, &now); err != nil || now == t.changes {
		return false, err
	}
	return true, q.exec(countBatch)
}

// join starts following changes for one more copy. It runs on the writer.
func (t *tracker) join(q *conn) (*subscriber, error) {
	sub := &subscriber{wake: make(chan struct{}, 1)}
	if !t.on.Load() {
		if _, err := q.get(`PRAGMA data_version`, nil, &t.version); err != nil {
			return nil, err
		}
		t.at, t.changes = walPos{}, -1
	}
	if err := q.exec(countBatch); err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.subs == nil {
		t.subs = map[*subscriber]bool{}
	}
	t.subs[sub] = true
	t.on.Store(true)
	return sub, nil
}

func (t *tracker) leave(sub *subscriber) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.subs, sub)
	t.on.Store(len(t.subs) > 0)
}

// take empties the set of a copy. giveBack undoes that.
func (t *tracker) take(sub *subscriber) pageSet {
	t.mu.Lock()
	defer t.mu.Unlock()
	set := sub.set
	sub.set = pageSet{}
	return set
}

func (t *tracker) giveBack(sub *subscriber, set pageSet) {
	t.mu.Lock()
	defer t.mu.Unlock()
	sub.set.merge(set)
}

func (t *tracker) dirty(sub *subscriber) (empty, all bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return sub.set.empty(), sub.set.all
}

// after reads what the transaction that was just committed added to the log.
func (t *tracker) after(database string) {
	if !t.on.Load() {
		return
	}
	var set pageSet
	at, err := scanLog(database+"-wal", t.at, set.add)
	if err != nil {
		t.lose()
		return
	}
	t.at = at
	t.mark(set)
}

var errLog = errors.New("the log of the database cannot be read")

// scanLog reads the frames that follow from, as SQLite recovers them: they carry
// the salts of the log and a checksum that runs on from the start of it. It
// calls page for those of whole transactions.
func scanLog(name string, from walPos, page func(uint32)) (walPos, error) {
	f, err := os.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return walPos{}, errLog
	} else if err != nil {
		return walPos{}, err
	}
	defer f.Close()
	var head [32]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		return walPos{}, errLog
	}
	magic := binary.BigEndian.Uint32(head[:4])
	size := int(binary.BigEndian.Uint32(head[8:]))
	if size == 1 {
		size = 1 << 16
	}
	if magic&^1 != 0x377f0682 || size < 512 || size > 1<<16 || size&(size-1) != 0 {
		return walPos{}, errLog
	}
	var order binary.ByteOrder = binary.LittleEndian
	if magic&1 != 0 {
		order = binary.BigEndian
	}
	salt := [8]byte(head[16:24])
	at := from
	if !at.known || at.salt != salt {
		at = walPos{known: true, salt: salt, offset: 32, sum: [2]uint32{binary.BigEndian.Uint32(head[24:]), binary.BigEndian.Uint32(head[28:])}}
	}
	if _, err := f.Seek(at.offset, io.SeekStart); err != nil {
		return walPos{}, err
	}
	in := bufio.NewReaderSize(f, 1<<18)
	frame := make([]byte, 24+size)
	sum, offset := at.sum, at.offset
	var pending []uint32
	for {
		if _, err := io.ReadFull(in, frame); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return at, nil
			}
			return walPos{}, err
		}
		if [8]byte(frame[8:16]) != salt {
			return at, nil
		}
		sum = walSum(order, sum, frame[:8])
		sum = walSum(order, sum, frame[24:])
		if sum != [2]uint32{binary.BigEndian.Uint32(frame[16:]), binary.BigEndian.Uint32(frame[20:])} {
			return at, nil
		}
		offset += int64(len(frame))
		pending = append(pending, binary.BigEndian.Uint32(frame))
		if binary.BigEndian.Uint32(frame[4:]) != 0 { // the last frame of a transaction
			for _, pgno := range pending {
				page(pgno)
			}
			pending = pending[:0]
			at.offset, at.sum = offset, sum
		}
	}
}

func walSum(order binary.ByteOrder, s [2]uint32, b []byte) [2]uint32 {
	for i := 0; i+8 <= len(b); i += 8 {
		s[0] += order.Uint32(b[i:]) + s[1]
		s[1] += order.Uint32(b[i+4:]) + s[0]
	}
	return s
}
