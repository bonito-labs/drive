package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/sharedlog"
)

// Several computers can share one database. Each has all of it in bonito.db,
// which only ever holds what is in the shared log, and everyone here reads that.
// A batch of writes runs in a working copy first. The pages it changed are
// offered to the log as the next round, and go into bonito.db once they are
// there. If another computer was first, the working copy is put back, takes the
// other round, and the batch runs again.
//
// Two rows of meta travel with the data: dataKey names it, and placeKey says
// which round it is at. A third one, turnKey, is there while a computer asks the
// others to wait.
const (
	dataKey    = "shared"
	placeKey   = "round"
	turnKey    = "turn"
	localFile  = "local.json"
	localLock  = "local.lock"
	sharedLock = "shared.lock"
)

// localSettings belong to one computer and are kept in localFile.
var localSettings = []string{"share", "share_address", "share_port", "domain"}

const computerKey = "computer"

// place is how far a database is: the number of a round and its nonce. A nonce
// ends with the id of the round before, so that rounds only fit in their order.
type place struct {
	seq   int64
	nonce string
}

func (p place) next() string { return newID("rnd") + "/" + p.id() }

func (p place) id() string { id, _, _ := strings.Cut(p.nonce, "/"); return id }

func (p place) text() string { return fmt.Sprintf("%d %s", p.seq, p.nonce) }

// place reads how far the database is. It is zero when nobody shares it.
func (q *conn) place() (place, error) {
	var p place
	var text string
	ok, err := q.get(`SELECT value FROM meta WHERE key = ?`, []any{placeKey}, &text)
	if err != nil || !ok {
		return p, err
	}
	if _, err := fmt.Sscan(text, &p.seq, &p.nonce); err != nil {
		return p, fmt.Errorf("cannot tell how far this copy is: %w", err)
	}
	return p, nil
}

// sharedID names the data that a database is a copy of, or is empty.
func (q *conn) sharedID() (id string, err error) {
	var one int
	if found, err := q.get(`SELECT 1 FROM sqlite_schema WHERE name = 'meta'`, nil, &one); err != nil || !found {
		return "", err
	}
	_, err = q.get(`SELECT value FROM meta WHERE key = ?`, []any{dataKey}, &id)
	return id, err
}

type shared struct {
	log sharedlog.Shared // nil when this process was not told where it is

	// The writer alone uses these.
	at      place
	main    *conn // only for patch
	look    *conn // reads bonito.db
	work    *work // nil until someone writes
	pending *offer
	broken  error // why nothing can go on
	before  *seen // what was here before the changes that nobody was told of yet
	calls   chan call
	streak  time.Time // when this computer began to write without a break
	ended   time.Time // when its last round was done
	took    time.Duration
	lost    int       // rounds that others wrote first, one after the other
	mine    string    // the nonce of the last round that was sent from here
	caught  bool      // it had the newest round once, so its own rounds are here
	asked   string    // the last turn that others waited for here
	until   time.Time // and how long

	began  bool // this Open began to share the data
	ctx    context.Context
	cancel context.CancelFunc

	me string // the name of this computer in the log

	mu    sync.Mutex
	state SharedState
	heard time.Time // when this was known to be the newest round, without the monotonic clock
	snap  sharedlog.Snapshot
	bytes int64 // of rounds since the snapshot
	retry time.Time

	others     others
	othersKept time.Time

	old  atomic.Bool // the tables are of an older version
	view atomic.Pointer[view]

	latest   atomic.Int64 // the time of the newest round
	active   atomic.Int64
	asleep   atomic.Bool
	reading  chan struct{}   // the poller or writer is fetching rounds
	checking <-chan struct{} // closed when the snapshot lookup ends, accessed with reading held
	nudge    chan struct{}
	due      chan struct{}
	saving   sync.Mutex // held while a snapshot is made

	// step is called at each point where a crash leaves something else behind,
	// and where several goroutines take turns.
	step func(name string) error
}

// SharedState says how this computer stands to the data it shares.
type SharedState struct {
	ID      string    `json:"id"`
	Seq     int64     `json:"seq"`               // the newest round that this computer has
	Heard   time.Time `json:"heard,omitzero"`    // when it last knew that there is no newer one
	Offline bool      `json:"offline"`           // the storage did not answer the last time
	Newer   bool      `json:"newer,omitempty"`   // Bonito has to be updated here
	Upgrade bool      `json:"upgrade,omitempty"` // an update of Bonito ends once the storage answers; until then the files can only be read
	Unknown bool      `json:"unknown"`           // a write waits to learn whether it was saved
	Problem string    `json:"problem,omitempty"`
}

// Shared returns nil when no other computer shares this data.
func (s *Store) Shared() *SharedState {
	if s.sh == nil {
		return nil
	}
	s.sh.mu.Lock()
	defer s.sh.mu.Unlock()
	now := s.sh.state
	now.Heard = s.sh.heard
	return &now
}

func (sh *shared) set(fn func(*SharedState)) {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	fn(&sh.state)
}

func (sh *shared) hears() {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	sh.heard, sh.state.Offline = wall(), false
}

func (sh *shared) silence() time.Duration {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if d := wall().Sub(sh.heard); d >= 0 {
		return d
	}
	return 1 << 62 // somebody set the clock back
}

// wall is the time of the clock on the wall, which goes on while a computer sleeps.
func wall() time.Time { return time.Now().Round(0) }

var (
	errNoStorage = errors.New("this data is shared through a storage. Start the server with the address and key of it")
	errTooLate   = errors.New("another computer put its data into this storage first. The data here is as it was. Choose a new folder to use what is there")
	errTwoPlaces = errors.New("large files go to the shared storage, so there cannot be another bucket")
)

func noCopies() error {
	return api.Errorf(api.CodeInvalid, "This server shares its data through a storage, where every computer finds it. It cannot be copied to or moved to another server.")
}

func needsUpdate() error {
	return api.Errorf(api.CodeUnavailable, "Another computer uses a newer Bonito with this data. Update Bonito here to change something. Until then you see things as they were before.")
}

func unreachable() error {
	return api.Errorf(api.CodeUnavailable, "The shared storage cannot be used now, so nothing was saved. bonito cloud status says what is wrong.")
}

func undecided() error {
	return api.Errorf(api.CodeUnavailable, "The shared storage did not say whether this was saved. Try again in a moment.")
}

func damagedRound() error {
	return api.Errorf(api.CodeUnavailable, "A change in the shared storage is damaged, so this computer cannot save or get anything newer. Its files can still be read. %s.", sharedlog.WayOut)
}

func tooLargeUpdate() error {
	return api.Errorf(api.CodeUnavailable, "This version of Bonito has to change more of the shared data at once than can go through the storage, so nothing was changed. The files here can be read as they were. To save something, go back to the version of Bonito that you had before.")
}

func newShared(s *Store, log sharedlog.Shared) *shared {
	sh := &shared{log: log, calls: make(chan call), nudge: make(chan struct{}, 1), due: make(chan struct{}, 1), step: s.opt.step}
	sh.reading = make(chan struct{}, 1)
	if sh.step == nil {
		sh.step = func(string) error { return nil }
	}
	sh.ctx, sh.cancel = context.WithCancel(bg)
	clock := s.now
	s.now = func() time.Time { return sh.after(clock()) }
	return sh
}

// maxAhead is how much the clock of another computer may be fast and still be followed.
const maxAhead = 10 * time.Minute

// after keeps the times of commits in their order when the clocks of two
// computers differ a little.
func (sh *shared) after(now time.Time) time.Time {
	if ahead := sh.latest.Load() - now.UnixNano(); ahead >= 0 && ahead < int64(maxAhead) {
		return now.Add(time.Duration(ahead + 1))
	}
	return now
}

// clock is the time of this computer alone.
func (s *Store) clock() time.Time {
	if s.opt.Now != nil {
		return s.opt.Now()
	}
	return time.Now()
}

// prepareShared makes the folder a copy of the shared data, or refuses. It runs
// before the database is opened.
func (s *Store) prepareShared(attached bool) error {
	log := s.opt.Shared
	if log == nil {
		return nil
	}
	if s.opt.Bucket != "" {
		return errTwoPlaces
	}
	s.sh = newShared(s, log)
	s.sh.state.ID = log.ID()
	name := filepath.Join(s.dir, databaseFile)
	var id string
	empty := true
	if size, err := fileSize(name); err != nil {
		return err
	} else if size > 0 {
		if err := onDatabase(bg, databaseURL(name), func(q *conn) (err error) {
			if err = refuseStopped(q); err != nil {
				return err
			}
			if id, err = q.sharedID(); err == nil {
				empty, err = q.unused()
			}
			return err
		}); err != nil {
			return err
		}
	}
	switch {
	case id == log.ID():
		return s.computer()
	case id != "":
		return fmt.Errorf("%s shares other data than this storage has. Choose a new folder, or connect to the storage it was used with", s.dir)
	case attached:
		return fmt.Errorf("the server in %s does not use this storage yet. Start it once, then try again", s.dir)
	}
	ctx, cancel := context.WithTimeout(s.sh.ctx, time.Minute)
	defer cancel()
	others, err := sharedHasData(ctx, log)
	switch {
	case err != nil:
		return fmt.Errorf("the first time, the shared storage has to be reached: %w", explain(err))
	case others && !empty:
		return fmt.Errorf("%s has data, and so has the shared storage. Bonito does not mix the two. Choose a new folder for the shared data, or an empty storage for the data here", s.dir)
	case others:
		err = s.joinShared()
	default:
		err = s.beginSharing()
	}
	return errors.Join(err, s.computer())
}

// knowShared refuses to change shared data without the others. Another process
// than the server may still read it.
func (s *Store) knowShared(q *conn) error {
	if s.sh != nil {
		return nil
	}
	id, err := q.sharedID()
	if err != nil || id == "" {
		return err
	}
	if !s.attached {
		// Before its first round the data is nobody else's. If that round got
		// there after all, this folder is not taken for a part of it.
		if at, err := q.place(); err != nil || at.seq > 0 {
			return cmp.Or(err, errNoStorage)
		}
		return q.exec(`DELETE FROM meta WHERE key IN (?, ?)`, dataKey, placeKey)
	}
	s.sh = newShared(s, nil)
	s.sh.state.ID = id
	return nil
}

func (s *Store) tables() int { return cmp.Or(s.opt.tables, len(migrations)) }

func notNewer(q *conn) error {
	var version int
	if _, err := q.get("PRAGMA user_version", nil, &version); err != nil {
		return err
	}
	if version > len(migrations) {
		return errors.New("this data was written by a newer Bonito. Update Bonito on this machine, then start it again")
	}
	return frozen(q)
}

func explain(err error) error {
	if errors.Is(err, sharedlog.ErrNewer) {
		return errors.New("another computer uses a newer Bonito with this data. Update Bonito here, then try again")
	}
	return err
}

func sharedHasData(ctx context.Context, log sharedlog.Shared) (bool, error) {
	if _, err := log.Latest(ctx); err == nil || !errors.Is(err, fs.ErrNotExist) {
		return err == nil, err
	}
	_, err := log.Read(ctx, 1)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil || errors.Is(err, sharedlog.ErrCompacted), err
}

// unused reports whether nobody has done anything with a database.
func (q *conn) unused() (bool, error) {
	var one int
	if found, err := q.get(`SELECT 1 FROM sqlite_schema LIMIT 1`, nil, &one); err != nil || !found {
		return !found, err
	}
	used, err := q.get(`SELECT 1 WHERE EXISTS (SELECT 1 FROM users) OR EXISTS (SELECT 1 FROM drives) OR EXISTS (SELECT 1 FROM tokens)`, nil, &one)
	return !used, err
}

// joinShared fills an empty folder with the newest snapshot. The rounds after
// it come once the store is open.
func (s *Store) joinShared() error {
	fresh := filepath.Join(s.dir, "joining.tmp")
	defer removeAll(fresh, fresh+"-wal", fresh+"-shm")
	if _, err := s.restoreLatest(s.sh.ctx, fresh, 0); err != nil {
		return explain(err)
	}
	name := filepath.Join(s.dir, databaseFile)
	if err := removeAll(name+"-wal", name+"-shm", name); err != nil {
		return err
	}
	return errors.Join(syncFile(fresh), os.Rename(fresh, name), syncDir(s.dir), private(name))
}

// restoreLatest writes the newest snapshot to a file and checks that it is one
// after the round that is here.
func (s *Store) restoreLatest(ctx context.Context, name string, after int64) (at place, err error) {
	for range 5 {
		// The log noted what is damaged, so an older one comes next.
		if at, err = s.restoreOne(ctx, name, after); !errors.Is(err, sharedlog.ErrDamaged) {
			break
		}
	}
	return at, err
}

func (s *Store) restoreOne(ctx context.Context, name string, after int64) (at place, err error) {
	log := s.sh.log
	snap, err := log.Latest(ctx)
	if errors.Is(err, fs.ErrNotExist) {
		return at, errors.New("another computer has begun to put its data into this storage and is not done. Try again when it is")
	} else if err != nil {
		return at, err
	}
	if snap.Schema > s.tables() {
		return at, sharedlog.ErrNewer
	}
	if snap.Seq <= after {
		return at, fmt.Errorf("the shared storage lacks changes that came after %d", after)
	}
	if err := removeAll(name, name+"-wal", name+"-shm"); err != nil {
		return at, err
	}
	need := uint64(snap.PageSize) * uint64(snap.Pages)
	if free, _, err := diskSpace(s.dir); err == nil && free < need+reserveStep {
		return at, api.Errorf(api.CodeFull, "The disk of this computer has too little room for the shared data, which needs %s. Free some space there, then try again.", Size(int64(need)))
	}
	if err := log.Restore(ctx, snap, name); err != nil {
		return at, err
	}
	err = onDatabase(ctx, databaseURL(name), func(q *conn) error {
		id, err := q.sharedID()
		if err != nil {
			return err
		}
		if at, err = q.place(); err != nil {
			return err
		}
		if id != log.ID() || at.seq != snap.Seq {
			return errors.New("the shared storage has a snapshot of something else")
		}
		return q.exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	})
	s.sh.mu.Lock()
	s.sh.snap, s.sh.bytes = snap, 0
	s.sh.mu.Unlock()
	if err == nil {
		s.heardOthers(snap.Time)
	}
	return at, err
}

// beginSharing marks the data here as what the empty storage will hold. The
// blocks of large files go there first, since others may need them at once.
func (s *Store) beginSharing() error {
	name := filepath.Join(s.dir, databaseFile)
	if err := private(name); err != nil {
		return err
	}
	return onDatabase(s.sh.ctx, poolURL(name), func(q *conn) error {
		is, err := q.shape()
		if err != nil {
			return err
		}
		if is.pages == 0 {
			if err := q.exec("PRAGMA auto_vacuum = INCREMENTAL"); err != nil {
				return err
			}
		}
		if err := q.exec("PRAGMA journal_mode = WAL"); err != nil {
			return err
		}
		if err := migrate(q); err != nil {
			return err
		}
		// Others would get the damage, and nothing here could take it back.
		if err := q.sound(); err != nil {
			return fmt.Errorf("%w. Nothing was shared. Run bonito admin verify to learn more", err)
		}
		alone := s.opt
		alone.Shared = nil
		from, err := newStore(s.dir, alone).openBlobs(q, true) // files here, or a bucket of its own
		if err != nil {
			return err
		}
		if err := s.sendBlocks(s.sh.ctx, q, from); err != nil {
			return err
		}
		// If this folder leaves the shared storage later, it may take its bucket again.
		if err := KeepClaim(s.sh.ctx, s.dir, s.dir); err != nil {
			return err
		}
		if err := s.sh.step("blocks-sent"); err != nil {
			return err
		}
		keep := map[string]string{}
		for _, key := range localSettings {
			var value string
			if ok, err := q.get(`SELECT value FROM meta WHERE key = ?`, []any{key}, &value); err != nil {
				return err
			} else if ok {
				keep[key] = value
			}
		}
		if err := s.changeLocal(func(all map[string]string) {
			for _, key := range localSettings {
				all[key] = keep[key]
			}
		}); err != nil {
			return err
		}
		if err := q.exec(`INSERT INTO meta (key, value) VALUES (?, ?), (?, ?)`, dataKey, s.sh.log.ID(), placeKey, place{0, newID("rnd")}.text()); err != nil {
			return err
		}
		s.sh.began = true
		return nil
	})
}

// leaveLocal is what the first round takes out of the data: what concerned one
// computer, or a server that others copied.
const leaveLocal = discardBrowserSetup + `DELETE FROM meta WHERE key IN ('bucket', 'bucket_id', 'share', 'share_address', 'share_port', 'domain', 'led', 'took', 'copied', 'free')
	OR key LIKE 'copy:%' OR key LIKE 'came:%'`

// openShared finishes opening on the writer: it catches up, and the first time
// it offers what is here.
func (s *Store) openShared() error {
	sh := s.sh
	if sh == nil || sh.log == nil || s.attached {
		return nil
	}
	first, early, away := false, false, false
	if err := s.call(sh.ctx, func() error {
		return s.alone(sh.ctx, func() error {
			// A process that was killed leaves its working copy. All others put
			// theirs away before they let go of the lock.
			if left, err := filepath.Glob(filepath.Join(s.dir, workPrefix+"*")); err == nil {
				removeAll(left...)
			}
			if err := s.align(); err != nil {
				return err
			}
			sh.old.Store(current(sh.look, s.tables()) != nil)
			if first = sh.at.seq == 0; first {
				return s.firstRound(sh.ctx)
			}
			removeAll(filepath.Join(s.dir, sentFile))
			early = sh.at.seq == 1 // it may have been stopped before the snapshot
			_, err := s.pullFor(sh.ctx, nil, openFor)
			s.upgraded()
			if err == nil && sh.old.Load() && !sh.caught {
				away = true // the poller gets the rest, and then upgrades
				return nil
			}
			if away = errors.Is(err, errOffline) || errors.Is(err, errNewer) || api.CodeOf(err) == api.CodeFull; away {
				s.log.Warn("opened the shared data without its newest changes", "error", err)
				return nil
			}
			return err
		})
	}); err != nil {
		return explain(err)
	}
	if err := s.dropKeys(); err != nil {
		return err
	}
	if sh.old.Load() {
		var err error
		if !away {
			err = s.queue(sh.ctx, job{run: upgrade, upgrade: true})
			away = api.CodeOf(err) == api.CodeUnavailable
		}
		if away {
			s.log.Warn("an update of Bonito has to change the shared data once, which was not possible yet. Until then the files can only be read", "error", cmp.Or(err, errors.New("not all changes of the other computers are here yet")))
			err = s.call(sh.ctx, func() error { return s.alone(sh.ctx, s.openView) })
		}
		if err != nil {
			return fmt.Errorf("this version of Bonito has to change the shared data once, which did not work: %w", err)
		}
	}
	if first || early {
		if err := s.snapshotIfDue(sh.ctx, true); err != nil && first {
			return fmt.Errorf("the data here is not all in the shared storage yet. Start the server again to go on: %w", err)
		}
	}
	return nil
}

// upgrade brings the shared data to this version, as one round for everybody.
func upgrade(t *txn) error {
	var version int
	if _, err := t.get("PRAGMA user_version", nil, &version); err != nil || version >= len(migrations) {
		return err
	}
	if err := frozen(t.conn); err != nil {
		return err
	}
	for ; version < len(migrations); version++ {
		if _, err := t.c.ExecContext(bg, fmt.Sprintf("%s; PRAGMA user_version = %d;", migrations[version], version+1)); err != nil {
			return fmt.Errorf("cannot upgrade the database to version %d: %w", version+1, err)
		}
	}
	return nil
}

// firstRound claims the empty storage. Its nonce was saved before, so that this
// computer knows its own round after a crash.
func (s *Store) firstRound(ctx context.Context) error {
	sh := s.sh
	giveUp := func(why error) error {
		s.dropWork()
		err := sh.main.commit(func() error { return sh.main.exec(`DELETE FROM meta WHERE key IN (?, ?)`, dataKey, placeKey) })
		return errors.Join(why, err)
	}
	if !sh.began { // an earlier start may have come further than it knew
		switch r, err := sh.log.Read(ctx, 1); {
		case err == nil && r.Nonce == sh.at.nonce:
			sh.hears()
			return s.take(r)
		case err == nil, errors.Is(err, sharedlog.ErrCompacted):
			return giveUp(errTooLate)
		case !errors.Is(err, fs.ErrNotExist):
			return s.offline(err)
		}
	}
	if err := s.needWork(); err != nil {
		return err
	}
	q := sh.work.q
	if err := q.exec("BEGIN IMMEDIATE"); err != nil {
		return err
	}
	if err := errors.Join(s.nameSent(q), q.exec(leaveLocal), q.exec(`UPDATE meta SET value = ? WHERE key = ?`, place{1, sh.at.nonce}.text(), placeKey), q.exec("COMMIT")); err != nil {
		return giveUp(err)
	}
	pages, err := s.pagesOf(sh.work.changed())
	if err != nil {
		return errors.Join(err, s.dropWork())
	}
	o, err := s.offerOf(sh.at.nonce, pages)
	if err != nil {
		return errors.Join(err, s.dropWork())
	}
	// A round that an earlier start sent may be there, and is not the same.
	o.reread = !sh.began
	err = s.offer(ctx, o)
	switch {
	case errors.Is(err, errAgain) || errors.Is(err, errForeign):
		return giveUp(errTooLate)
	case errors.Is(err, errOffline) && sh.began: // it is not in the log
		return giveUp(err)
	}
	return err
}

// rename gives this computer another name in the log.
func (s *Store) rename() {
	me := newID("cmp")
	if err := s.changeLocal(func(all map[string]string) { all[computerKey] = me }); err != nil {
		s.log.Warn("another computer has the name of this one, which cannot be changed", "error", err)
		return
	}
	s.sh.me = me
}

// readLocal returns the settings of this computer.
func (s *Store) readLocal() (map[string]string, error) {
	// Windows cannot replace local.json while a reader has it open.
	// On Unix a reader can finish reading the old file after the rename.
	if runtime.GOOS == "windows" {
		lock, err := s.waitLock(bg, localLock)
		if err != nil {
			return nil, err
		}
		defer unlock(lock)
	}
	return s.readLocalFile()
}

func (s *Store) readLocalFile() (map[string]string, error) {
	all := map[string]string{}
	data, err := os.ReadFile(filepath.Join(s.dir, localFile))
	if errors.Is(err, fs.ErrNotExist) {
		return all, nil
	} else if err != nil {
		return nil, err
	}
	return all, json.Unmarshal(data, &all)
}

func (s *Store) changeLocal(fn func(all map[string]string)) error {
	// The server and attached commands can both change settings. Keep this
	// lock separate from sharedLock, which a round may already hold.
	lock, err := s.waitLock(bg, localLock)
	if err != nil {
		return err
	}
	defer unlock(lock)
	all, err := s.readLocalFile()
	if err != nil {
		return err
	}
	fn(all)
	data, err := json.Marshal(all)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir, localFile+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = flush(f)
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return errors.Join(os.Rename(f.Name(), filepath.Join(s.dir, localFile)), syncDir(s.dir))
}

// computer gives this folder a name in the log.
func (s *Store) computer() error {
	all, err := s.readLocal()
	if err != nil {
		return err
	}
	if s.sh.me = all[computerKey]; s.sh.me == "" {
		s.sh.me = newID("cmp")
		if err := s.changeLocal(func(all map[string]string) { all[computerKey] = s.sh.me }); err != nil {
			return err
		}
	}
	if text := all[othersKey]; text != "" {
		s.loadOthers(text)
	}
	return nil
}

func (s *Store) isLocal(key string) bool { return s.sh != nil && slices.Contains(localSettings, key) }

// slide is how old a session may get before it is extended. Each time is a round
// for every computer when they share the data.
func (s *Store) slide() time.Duration {
	if s.sh != nil {
		return sessionTime / 4
	}
	return sessionSlide
}

// refuseSharedFolder keeps a folder with shared data from becoming the copy of a server.
func refuseSharedFolder(name string) error {
	return onDatabase(bg, databaseURL(name), func(q *conn) error {
		if id, err := q.sharedID(); err != nil || id == "" {
			return err
		}
		return noCopies()
	})
}
