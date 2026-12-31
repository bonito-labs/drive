package sharedlog

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/remote"
)

/*
The bucket holds

	bonito.json                      which shared data this is
	log/<seq>                        a round; to create it is to commit it
	parts/<base>/<hash>              pages of a round too large for one object
	snapshots/<seq>-<random>         a whole database, as a list of chunks
	snapshots/<seq>-<random>.draft   the same, while the chunks are uploaded
	chunks/<hash><random>            a piece of a database
	chunks/<hash><random>.bad        says that the piece is damaged
	floor/<seq>                      rounds up to seq may be gone
	wanted/<seq>                     a computer found this round damaged

Why old rounds can go without a fork. To delete log/n frees its name, and a
computer that was away could create it again. Three rules prevent harm:

 1. Compact creates floor/f before it deletes any round up to f, and deletes
    only after it has itself known floor/f for wait (3 hours). The highest
    floor never goes.
 2. Append(n) and Read(n) rely on a listing of floor/ that showed nothing at
    or above n. If guard (1 hour) has passed since they asked for it when the
    answer about log/n comes, they list again and judge by the new one.
 3. A round at or below the floor is never read, whatever is under its name.

Say Append(n) returns nil. If its last listing is from after the answer, log/n
could not be deleted before the object was created. Otherwise the object was
created less than guard after a listing without a floor at n, so that floor is
younger than guard, and nobody deletes log/n before the floor is as old as
wait. Either way the name was free because nobody had ever used it. The same
holds for what Read finds, and for a name that it finds unused. A create that
arrives days late can only make an object that rule 3 hides and a later
Compact deletes.

No clocks of two computers are ever compared for this. Each one measures for
itself how much time has passed: guard with the wall or the monotonic clock,
whichever says more, as sleep must count; wait with whichever says less. What
remains is a clock that runs three times too fast or slow, or one that is set
back during sleep by about as long as the sleep.
*/

const (
	identityName = "bonito.json"
	logDir       = "log/"
	partsDir     = "parts/"
	snapDir      = "snapshots/"
	chunkDir     = "chunks/"
	floorDir     = "floor/"
	wantedDir    = "wanted/"
	draftEnd     = ".draft"
	badEnd       = ".bad"

	guard = time.Hour
	wait  = 3 * guard

	// reach is how many rounds after its base a part may still be used. The
	// parts of base go when the floor is reach above it. No writer can commit
	// them any more then, and nobody has to find out which ones are in use.
	reach = 1000

	format = 1
	tries  = 3
)

func numbered(dir string, n int64) string { return fmt.Sprintf("%s%019d", dir, n) }

func logName(seq int64) string  { return numbered(logDir, seq) }
func partDir(base int64) string { return numbered(partsDir, base) }

// numberIn reads the number that a name begins with after dir.
func numberIn(name, dir string) (int64, bool) {
	rest := strings.TrimPrefix(name, dir)
	if len(rest) < 19 {
		return 0, false
	}
	n, err := strconv.ParseInt(rest[:19], 10, 64)
	return n, err == nil && n > 0
}

// Log is the shared log in a bucket.
type Log struct {
	objects remote.Objects
	id      string
	now     func() time.Time
	log     *slog.Logger
	keep    time.Duration

	mu     sync.Mutex
	floor  int64         // the highest one known
	looked time.Time     // when the last listing of floors was asked for
	top    int64         // the highest round known to exist
	rival  []byte        // the round that made the last Append fail
	rivals int64         // its number
	wants  int64         // the damaged round that this computer told the others of
	wanted time.Time     // and when
	large  chan struct{} // holds one thing while a round in parts is read

	compacting sync.Mutex
	waiting    map[string]time.Time // since when Compact could delete a name
	owed       int64                // the floor that full storage did not take
	cleared    int64                // the floor up to which the rounds went
	clearedAt  time.Time
}

var _ Shared = (*Log)(nil)

type identity struct {
	Bonito string `json:"bonito"`
	Format int    `json:"format"`
	ID     string `json:"id"`
}

const identityText = "shared drives"

// Open connects to the shared data in a bucket and begins it when the bucket is
// empty.
func Open(ctx context.Context, objects remote.Objects, o Options) (*Log, error) {
	l := &Log{objects: objects, now: o.Now, log: o.Log, keep: cmp.Or(o.Keep, 7*24*time.Hour), large: make(chan struct{}, 1)}
	if l.now == nil {
		l.now = time.Now
	}
	if l.log == nil {
		l.log = slog.New(slog.DiscardHandler)
	}
	id, err := l.identity(ctx)
	if errors.Is(err, fs.ErrNotExist) {
		id, err = l.begin(ctx)
	}
	if err != nil {
		return nil, err
	}
	l.id = id
	if _, err := l.look(ctx); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *Log) identity(ctx context.Context) (string, error) {
	data, err := l.get(ctx, identityName, 64<<10)
	if err != nil {
		return "", err
	}
	var i identity
	if json.Unmarshal(data, &i) != nil || i.Bonito != identityText || i.Format < 1 {
		return "", errors.New("the storage holds a file bonito.json that Bonito did not write. Choose an empty bucket or folder")
	}
	if i.Format > format {
		return "", ErrNewer
	}
	if i.ID == "" || len(i.ID) > maxText {
		return "", damaged("%s has no valid ID", identityName)
	}
	return i.ID, nil
}

var errStop = errors.New("stop")

// ofServer reports whether an object is from a server that keeps its large files
// in the same bucket. It looks only at names like these, and the log at none of them.
func ofServer(name string) bool {
	dir, base := path.Split(name)
	for _, ours := range []string{logDir, partsDir, snapDir, chunkDir, floorDir, wantedDir, "blocks/"} {
		if strings.HasPrefix(dir, ours) {
			return false
		}
	}
	return base == "bonito.txt" || api.ValidHash(base)
}

// begin creates the identity. Of several computers one succeeds and the others
// take what it made.
func (l *Log) begin(ctx context.Context) (string, error) {
	found := ""
	if err := l.list(ctx, "", "", func(name string) error {
		if strings.HasPrefix(name, remote.Scratch[0]) {
			return nil // another computer checks the storage, or died while it did
		}
		if ofServer(name) {
			return nil
		}
		found = name
		return errStop
	}); err != nil && !errors.Is(err, errStop) {
		return "", err
	}
	if found != "" {
		// Another computer may have begun since the first look.
		id, err := l.identity(ctx)
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("the storage is not empty and Bonito did not set it up: it holds %q. Choose an empty bucket or folder", found)
		}
		return id, err
	}
	mine := identity{identityText, format, rand.Text()}
	data, err := json.Marshal(mine)
	if err != nil {
		return "", err
	}
	err = l.objects.Create(ctx, identityName, data)
	if err == nil {
		return mine.ID, nil
	}
	if errors.Is(err, remote.ErrExists) || unclear(err) {
		if id, err := l.identity(ctx); !errors.Is(err, fs.ErrNotExist) {
			return id, err
		}
	}
	return "", fmt.Errorf("set up the shared storage: %w", err)
}

func (l *Log) ID() string { return l.id }

func (l *Log) Objects() remote.Objects { return l.objects }

// unclear reports whether a change may have been made in spite of err.
func unclear(err error) bool {
	return errors.Is(err, remote.ErrUnavailable) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (l *Log) get(ctx context.Context, name string, limit int) ([]byte, error) {
	r, err := l.objects.Get(ctx, name, 0, int64(limit)+1)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	if len(data) > limit {
		return nil, damaged("%s is too large", name)
	}
	return data, nil
}

// list leaves out empty objects, with which some storage marks folders.
func (l *Log) list(ctx context.Context, prefix, after string, fn func(name string) error) error {
	return l.objects.List(ctx, prefix, after, func(o remote.Object) error {
		if o.Size == 0 {
			return nil
		}
		return fn(o.Name)
	})
}

// Sizes returns the sizes of at most most objects in log/ after a round. It is
// only a hint. A round in parts looks small, and Read may refuse one that is here.
func Sizes(ctx context.Context, objects remote.Objects, after int64, most int) (map[int64]int64, error) {
	sizes := map[int64]int64{}
	err := objects.List(ctx, logDir, logName(after), func(o remote.Object) error {
		if seq, ok := numberIn(o.Name, logDir); ok {
			sizes[seq] = o.Size
		}
		if len(sizes) == most {
			return errStop
		}
		return nil
	})
	if errors.Is(err, errStop) {
		err = nil
	}
	return sizes, err
}

// each runs fn for 0 to n-1, a few at a time, and stops at the first error.
func each(ctx context.Context, n int, fn func(ctx context.Context, i int) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(n, 4) {
		wg.Go(func() {
			for ctx.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				if err := fn(ctx, i); err != nil {
					cancel(err)
				}
			}
		})
	}
	wg.Wait()
	return context.Cause(ctx)
}

// passed returns the least and the most time that can have passed. The clocks
// disagree after sleep, which the monotonic one may leave out, and after
// somebody set the wall clock.
func passed(from, to time.Time) (least, most time.Duration) {
	steady, wall := to.Sub(from), to.Round(0).Sub(from.Round(0))
	if wall < 0 {
		return wall, math.MaxInt64
	}
	return min(steady, wall), max(steady, wall)
}

// look asks which rounds may be gone and whether the data is still the same.
// It returns all floors that are there.
func (l *Log) look(ctx context.Context) ([]int64, error) {
	at := l.now()
	id, err := l.identity(ctx)
	if errors.Is(err, fs.ErrNotExist) || err == nil && id != l.id {
		return nil, errors.New("the storage no longer holds the drives that this computer was connected to")
	}
	if err != nil {
		return nil, err
	}
	var floors []int64
	if err := l.list(ctx, floorDir, "", func(name string) error {
		n, ok := numberIn(name, floorDir)
		if !ok {
			return damaged("%s should not be there", name)
		}
		floors = append(floors, n)
		return nil
	}); err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.looked = at
	for _, n := range floors {
		l.floor = max(l.floor, n)
	}
	return floors, nil
}

func (l *Log) lowest() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.floor
}

// gone reports whether round seq may have been deleted.
func (l *Log) gone(ctx context.Context, seq int64) (bool, error) {
	l.mu.Lock()
	_, age := passed(l.looked, l.now())
	gone := seq <= l.floor
	l.mu.Unlock()
	if gone || age < guard {
		return gone, nil
	}
	if _, err := l.look(ctx); err != nil {
		return false, err
	}
	return seq <= l.lowest(), nil
}

// fetch gets log/seq. It asks whether the round is gone after it has the
// answer: see rule 2.
func (l *Log) fetch(ctx context.Context, seq int64) ([]byte, error) {
	if seq <= l.lowest() {
		return nil, ErrCompacted
	}
	data, err := l.get(ctx, logName(seq), maxObject)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	gone, goneErr := l.gone(ctx, seq)
	if goneErr != nil {
		return nil, goneErr
	}
	if gone {
		return nil, ErrCompacted
	}
	if err == nil {
		l.exists(seq)
	}
	return data, err
}

func (l *Log) exists(seq int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.top = max(l.top, seq)
}

// Read returns a round, ErrCompacted when it may be deleted by now, or
// fs.ErrNotExist. After ErrUnknown from Append, fs.ErrNotExist does not rule out
// that the round still arrives. To give it up is safe all the same: if it does
// arrive, the next Append returns ErrTaken and Read shows it. To Append the
// same round again settles it for good.
//
// After ErrDamaged the only way past the round is a snapshot that has it.
func (l *Log) Read(ctx context.Context, seq int64) (Round, error) {
	if seq < 1 {
		return Round{}, fmt.Errorf("there is no round %d", seq)
	}
	r, err := l.read(ctx, seq)
	if errors.Is(err, ErrDamaged) { // perhaps only on its way
		r, err = l.read(ctx, seq)
	}
	if errors.Is(err, ErrDamaged) {
		l.want(ctx, seq)
		err = fmt.Errorf("%w. %s", err, WayOut)
	}
	return r, err
}

// want asks the computers that have a round for a snapshot. It does so again
// after a while, as Compact forgets it once there is a snapshot, and that one can
// be damaged too.
func (l *Log) want(ctx context.Context, seq int64) {
	at := l.now()
	l.mu.Lock()
	_, age := passed(l.wanted, at)
	told := l.wants == seq && age < guard
	l.mu.Unlock()
	if told {
		return
	}
	if err := l.objects.Create(ctx, numbered(wantedDir, seq), []byte(l.id)); err != nil && !errors.Is(err, remote.ErrExists) {
		l.log.Warn("cannot ask other computers for a snapshot", "error", err)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.wants, l.wanted = seq, at
}

// damages returns the damaged rounds, the oldest first.
func (l *Log) damages(ctx context.Context) (all []int64, err error) {
	err = l.list(ctx, wantedDir, "", func(name string) error {
		if n, ok := numberIn(name, wantedDir); ok {
			all = append(all, n)
		}
		return nil
	})
	return all, err
}

func (l *Log) read(ctx context.Context, seq int64) (Round, error) {
	l.mu.Lock()
	var data []byte
	if l.rivals == seq && seq > l.floor {
		data, l.rival, l.rivals = l.rival, nil, 0
	}
	l.mu.Unlock()
	if data == nil {
		var err error
		if data, err = l.fetch(ctx, seq); err != nil {
			return Round{}, err
		}
	}
	h, err := decodeHead(data)
	if err == nil && (h.id != l.id || h.Seq != seq) {
		err = damaged("it belongs to other data")
	}
	if err == nil && len(h.parts) == 0 {
		h.Changed, err = unpack(h.packed, h.PageSize, h.Pages)
	} else if err == nil {
		h.Changed, err = l.readParts(ctx, h)
	}
	if err != nil {
		return Round{}, fmt.Errorf("round %d: %w", seq, err)
	}
	return h.Round, nil
}

func (l *Log) readParts(ctx context.Context, h head) ([]Page, error) {
	// Several rounds may be read at once, but a large one can fill the memory.
	select {
	case l.large <- struct{}{}:
		defer func() { <-l.large }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	pieces := make([][]Page, len(h.parts))
	var total atomic.Int64
	if err := each(ctx, len(h.parts), func(ctx context.Context, i int) error {
		p := h.parts[i]
		data, err := l.get(ctx, p.name(), maxObject)
		if errors.Is(err, fs.ErrNotExist) {
			// Never pass this on: it would look like a round not yet written.
			if _, err := l.look(ctx); err != nil {
				return err
			}
			if h.Seq <= l.lowest() {
				return ErrCompacted
			}
			return damaged("%s is missing", p.name())
		}
		if err != nil {
			return err
		}
		if sha256.Sum256(data) != p.sum {
			return damaged("%s has a wrong checksum", p.name())
		}
		if pieces[i], err = unpack(data, h.PageSize, h.Pages); err != nil {
			return err
		}
		if total.Add(int64(len(pieces[i])*h.PageSize)) > int64(maxRound) {
			return damaged("it is larger than any change can be")
		}
		return nil
	}); err != nil {
		return nil, err
	}
	pages := slices.Concat(pieces...)
	for i := 1; i < len(pages); i++ {
		if pages[i].No <= pages[i-1].No {
			return nil, damaged("pages are out of order")
		}
	}
	return pages, nil
}

// checked returns r with its pages in order. Pages behind the end of the
// database are left out: a transaction that made it shorter may name them.
func checked(r Round) (Round, error) {
	if r.Seq < 1 || r.Writer == "" || r.Nonce == "" || len(r.Writer) > maxText || len(r.Nonce) > maxText ||
		r.Schema < 0 || r.Schema > math.MaxInt32 || !goodPageSize(r.PageSize) {
		return r, errors.New("the round is not valid")
	}
	byNumber := func(a, b Page) int { return cmp.Compare(a.No, b.No) }
	if !slices.IsSortedFunc(r.Changed, byNumber) {
		r.Changed = slices.Clone(r.Changed)
		slices.SortFunc(r.Changed, byNumber)
	}
	for i, p := range r.Changed {
		if p.No == 0 || len(p.Data) != r.PageSize || i > 0 && r.Changed[i-1].No == p.No {
			return r, fmt.Errorf("page %d of the round is not valid", p.No)
		}
	}
	if end := slices.IndexFunc(r.Changed, func(p Page) bool { return p.No > r.Pages }); end >= 0 {
		r.Changed = r.Changed[:end]
	}
	if len(r.Changed)*r.PageSize > maxRound {
		return r, ErrTooLarge
	}
	return r, nil
}

// Append may be called again with the same round after ErrUnknown, also when
// the round is there: Writer and Nonce tell.
func (l *Log) Append(ctx context.Context, r Round) error {
	r, err := checked(r)
	if err != nil {
		return err
	}
	if gone, err := l.gone(ctx, r.Seq); err != nil {
		return err
	} else if gone {
		return ErrTaken
	}
	if err := l.follows(ctx, r.Seq); err != nil {
		return err
	}
	h := head{Round: r, id: l.id}
	if pieces := split(r.Changed, r.PageSize); len(pieces) == 1 {
		h.packed = pack(pieces[0])
	} else if h.parts, err = l.upload(ctx, r.Seq, pieces); err != nil {
		return err
	}
	data := h.encode()
	if len(data) > maxObject {
		return errors.New("the change is too large")
	}

	lost := false // whether an answer was
	for try := range tries {
		if try > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(time.Duration(try*try) * 250 * time.Millisecond):
			}
		}
		if ctx.Err() != nil {
			if !lost {
				return ctx.Err()
			}
			break
		}
		err = l.objects.Create(ctx, logName(r.Seq), data)
		switch {
		case err == nil:
			return l.confirm(ctx, r.Seq)
		case errors.Is(err, remote.ErrExists):
			return l.compare(ctx, r)
		case unclear(err):
			lost = true
		case !lost:
			return fmt.Errorf("save the change: %w", err)
		}
	}
	return fmt.Errorf("%w: %w", ErrUnknown, err)
}

// follows refuses a round after a gap. It needs a request only for the first
// round after a start.
func (l *Log) follows(ctx context.Context, seq int64) error {
	l.mu.Lock()
	known := max(l.top, l.floor)
	l.mu.Unlock()
	if seq-1 <= known {
		return nil
	}
	_, err := l.objects.Size(ctx, logName(seq-1))
	if errors.Is(err, fs.ErrNotExist) {
		return damaged("round %d, which the change is based on, is missing", seq-1)
	}
	if err == nil {
		l.exists(seq - 1)
	}
	return err
}

// confirm applies rule 2 to a round that was just created.
func (l *Log) confirm(ctx context.Context, seq int64) error {
	gone, err := l.gone(ctx, seq)
	if err == nil && gone {
		// Either the name was free again, or the round became old while the
		// answer was under way. Nobody can tell.
		err = ErrCompacted
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnknown, err)
	}
	l.exists(seq)
	return nil
}

// compare finds out whose round it is that exists. It may be r itself, from an
// attempt whose answer was lost here or in the client of the storage.
func (l *Log) compare(ctx context.Context, r Round) error {
	data, err := l.fetch(ctx, r.Seq)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnknown, err)
	}
	h, err := decodeHead(data)
	if err != nil && !errors.Is(err, ErrNewer) {
		return fmt.Errorf("%w: %w", ErrUnknown, err)
	}
	if err == nil && h.Writer == r.Writer && h.Nonce == r.Nonce {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rival, l.rivals = data, r.Seq
	return ErrTaken
}

// upload stores the parts of a large round, except those that an earlier
// attempt has left.
func (l *Log) upload(ctx context.Context, seq int64, pieces [][]Page) ([]part, error) {
	there := map[string]int64{}
	if err := l.list(ctx, partsDir, partDir(max(1, seq-reach)), func(name string) error {
		base, ok := numberIn(name, partsDir)
		if base > seq {
			return errStop
		}
		if _, sum, found := strings.Cut(strings.TrimPrefix(name, partsDir), "/"); ok && found {
			there[sum] = base
		}
		return nil
	}); err != nil && !errors.Is(err, errStop) {
		return nil, err
	}
	parts := make([]part, len(pieces))
	err := each(ctx, len(pieces), func(ctx context.Context, i int) error {
		data := pack(pieces[i])
		p := part{seq, sha256.Sum256(data)}
		if base, ok := there[hex.EncodeToString(p.sum[:])]; ok {
			p.base = base
		} else if err := l.objects.Create(ctx, p.name(), data); err != nil && !errors.Is(err, remote.ErrExists) {
			return fmt.Errorf("save a part of the change: %w", err)
		}
		parts[i] = p
		return nil
	})
	return parts, err
}
