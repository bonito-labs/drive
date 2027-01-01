package store

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

const (
	replicaFile = "replica.db"
	applyFile   = "apply.log"
	logMagic    = "bonilog1"
	seqJump     = 1 << 32 // no version of a lost time can have a later number
	sweepEvery  = 24 * time.Hour
	keepFree    = 64 << 20
)

// Settings are what belongs to the place where a copy takes over, and not to
// the server that it is a copy of.
type Settings struct {
	Share          string `json:"share,omitempty"` // the meta value "share"
	EndAgentTokens bool   `json:"endAgentTokens,omitempty"`
}

// ReplicaOptions says how to keep a copy.
type ReplicaOptions struct {
	Options          // Bucket, Getenv, Log and Now
	Place   Settings // for when a move tells this server to lead
	Replace bool     // put aside the data that is here; for the target of a move
}

// ReplicaState is what a copy has.
type ReplicaState struct {
	Whole      bool      `json:"whole"` // it can take over
	Epoch      string    `json:"epoch,omitempty"`
	Count      int64     `json:"count"`
	Last       time.Time `json:"last,omitzero"` // when the last round was applied, by this clock
	Pages      uint32    `json:"pages"`
	PageSize   int       `json:"pageSize,omitempty"`
	Missing    int       `json:"missing,omitempty"`
	Refused    string    `json:"refused,omitempty"` // why the other server's last offer was not taken
	Connected  bool      `json:"connected,omitempty"`
	TakingOver bool      `json:"takingOver,omitempty"`
}

type takeOver struct {
	ID    string   `json:"id"`
	Led   bool     `json:"led,omitempty"` // by a move: same epoch, same numbers
	Place Settings `json:"place"`
}

type followState struct {
	Version  int       `json:"version"`
	Epoch    string    `json:"epoch,omitempty"`
	Count    int64     `json:"count"`
	PageSize int       `json:"pageSize,omitempty"`
	Pages    uint32    `json:"pages"`
	Whole    bool      `json:"whole"`
	Last     time.Time `json:"last,omitzero"`
	Missing  []string  `json:"missing,omitempty"`
	Refused  string    `json:"refused,omitempty"`
	Bucket   string    `json:"bucket,omitempty"`
	BucketID string    `json:"bucketId,omitempty"`
	Take     *takeOver `json:"takeOver,omitempty"`
}

// ErrLeads is what Receive returns once a move has put this server in charge.
// The Replica is closed, and Open now takes the folder.
var ErrLeads = errors.New("this server leads now")

// Replica is a data folder that follows another server.
type Replica struct {
	dir   string
	opt   ReplicaOptions
	blobs Blobs

	busy sync.Mutex // one of Receive, TakeOver, Again and Close

	mu    sync.Mutex // the fields below
	st    followState
	conn  io.Closer
	wants int // calls that wait for Receive to end
	lock  *os.File
	swept time.Time

	// step is called at each point where a crash leaves something else behind.
	step func(name string) error
}

// OpenReplica opens a folder as a copy, making one of an empty folder. From
// then on the folder does not lead until it takes over.
func OpenReplica(dir string, opt ReplicaOptions) (*Replica, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("cannot use %s for data: %w", dir, err)
	}
	lock, err := lockFile(filepath.Join(dir, "lock"))
	if err != nil {
		return nil, lockError(err, dir)
	}
	r := &Replica{dir: dir, opt: opt, lock: lock, step: func(string) error { return nil }}
	if err := r.open(); err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	return r, nil
}

func (r *Replica) path(name string) string { return filepath.Join(r.dir, name) }

func there(name string) (bool, error) {
	_, err := os.Stat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (r *Replica) open() error {
	data, err := os.ReadFile(r.path(followFile))
	fresh := errors.Is(err, fs.ErrNotExist)
	if err != nil && !fresh {
		return err
	}
	led, err := there(r.path(databaseFile))
	if err != nil {
		return err
	}
	if led && r.st.Take == nil {
		if err := refuseSharedFolder(r.path(databaseFile)); err != nil {
			return err
		}
	}
	if fresh {
		if led && !r.opt.Replace {
			return fmt.Errorf("%s has data already. A copy needs a folder of its own", r.dir)
		}
		r.st = followState{Version: 1}
	} else if err := json.Unmarshal(data, &r.st); err != nil || r.st.Version != 1 {
		return fmt.Errorf("%s cannot be read by this version of Bonito", r.path(followFile))
	}

	bucket := r.opt.Bucket
	if bucket == "" {
		bucket = r.st.Bucket
	}
	if bucket == "" {
		disk, err := NewDisk(r.path("blocks"))
		if err != nil {
			return err
		}
		disk.sweep()
		disk.early = sameDevice(r.dir, disk.dir) // the log's sync comes after
		r.blobs = disk
	} else {
		ctx, cancel := context.WithTimeout(bg, time.Minute)
		defer cancel()
		opt := r.opt.Options
		opt.Bucket = bucket
		if r.st.Take == nil || !led {
			b, id, err := claimBucket(ctx, r.dir, opt)
			if err != nil {
				return err
			}
			r.blobs, r.st.Bucket, r.st.BucketID = b, bucket, id
		}
	}
	// The folder stops leading before its database is put aside.
	if err := r.save(); err != nil {
		return err
	}
	if led && r.st.Take == nil {
		for _, name := range []string{databaseFile + "-wal", databaseFile + "-shm", databaseFile} {
			if err := os.Rename(r.path(name), r.path(name+".replaced")); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return syncDir(r.dir)
	}
	return nil
}

// save writes follow.json so that it is either the old or the new one.
func (r *Replica) save() error {
	r.mu.Lock()
	data, err := json.Marshal(r.st)
	r.mu.Unlock()
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(r.dir, followFile+".*")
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
	if err := os.Rename(f.Name(), r.path(followFile)); err != nil {
		return err
	}
	return syncDir(r.dir)
}

func (r *Replica) change(fn func(*followState)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fn(&r.st)
}

// State says what the copy has.
func (r *Replica) State() ReplicaState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return ReplicaState{
		Whole: r.st.Whole, Epoch: r.st.Epoch, Count: r.st.Count, Last: r.st.Last, Pages: r.st.Pages, PageSize: r.st.PageSize,
		Missing: len(r.st.Missing), Refused: r.st.Refused, Connected: r.conn != nil, TakingOver: r.st.Take != nil,
	}
}

// interrupt ends a Receive and takes its place.
func (r *Replica) interrupt() (done func()) {
	r.mu.Lock()
	r.wants++
	if r.conn != nil {
		r.conn.Close()
	}
	r.mu.Unlock()
	r.busy.Lock()
	r.mu.Lock()
	r.wants--
	r.mu.Unlock()
	return r.busy.Unlock
}

// Close releases the folder.
func (r *Replica) Close() error {
	defer r.interrupt()()
	return r.release()
}

func (r *Replica) release() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lock == nil {
		return nil
	}
	err := r.lock.Close()
	r.lock = nil
	return err
}

func (r *Replica) held() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lock == nil {
		return errors.New("this copy is closed")
	}
	return nil
}

// Again throws the copy away, to start from nothing with the next connection.
// The blocks stay, as they are known by what is in them.
func (r *Replica) Again() error {
	defer r.interrupt()()
	if err := r.held(); err != nil {
		return err
	}
	if r.State().TakingOver {
		return errors.New("this server is taking over, so it follows nobody any more")
	}
	// Not whole before the database goes.
	r.change(func(s *followState) {
		*s = followState{Version: 1, Bucket: s.Bucket, BucketID: s.BucketID}
	})
	if err := r.save(); err != nil {
		return err
	}
	return errors.Join(removeAll(r.path(applyFile), r.path(replicaFile), r.path(replicaFile+"-wal"), r.path(replicaFile+"-shm")), syncDir(r.dir))
}

// Receive takes what a leader sends over conn until the connection ends. It
// closes conn.
func (r *Replica) Receive(ctx context.Context, conn io.ReadWriteCloser) (err error) {
	if !r.busy.TryLock() {
		conn.Close()
		return errors.New("this copy is busy with another connection")
	}
	defer r.busy.Unlock()
	defer conn.Close()
	if err := r.held(); err != nil {
		return err
	}
	r.mu.Lock()
	if r.wants > 0 {
		r.mu.Unlock()
		return errors.New("this copy is being closed or changed")
	}
	r.conn = conn
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.conn = nil
		r.mu.Unlock()
		if ctx.Err() != nil && err != nil && !errors.Is(err, ErrLeads) {
			err = ctx.Err()
		}
	}()
	defer context.AfterFunc(ctx, func() { conn.Close() })()

	take := r.st.Take
	if take != nil && !take.Led {
		return errors.New("this server is taking over, so it follows nobody any more")
	}
	if take == nil {
		if err := r.replay(); err != nil {
			return err
		}
	}
	w := newWire(conn, copyTimeout)
	h := hello{Proto: copyProtocol, Schema: len(migrations), Epoch: r.st.Epoch, Count: r.st.Count, PageSize: r.st.PageSize, Pages: r.st.Pages, Whole: r.st.Whole}
	if err := w.say(mHello, h); err != nil {
		return err
	}
	var leader roundHead
	if err := w.expect(mWelcome, &leader); err != nil {
		var refused *CopyRefused
		if errors.As(err, &refused) {
			r.change(func(s *followState) { s.Refused = refused.Reason })
			err = errors.Join(err, r.save())
		}
		return err
	}
	if take == nil {
		if leader.Schema > len(migrations) {
			return r.refuse(w, newerLeader)
		}
		if r.st.Epoch != "" && leader.Epoch != r.st.Epoch {
			return r.refuse(w, otherLeader)
		}
	}
	if err := w.say(mReady, struct{}{}); err != nil {
		return err
	}
	for {
		kind, data, err := w.recv()
		if err != nil {
			return err
		}
		switch {
		case kind == mLead:
			var order leadOrder
			if err := decode(data, &order); err != nil {
				return err
			}
			return r.lead(ctx, w, order.ID)
		case take != nil:
			return errProtocol
		case kind == mWant:
			err = r.sendHashes(w)
		case kind == mRound:
			var head roundHead
			if err = decode(data, &head); err == nil {
				err = r.round(ctx, w, head)
			}
		default:
			err = errProtocol
		}
		if err != nil {
			return err
		}
	}
}

const (
	newerLeader = "The other server runs a newer Bonito. Update Bonito here, then the copy goes on."
	otherLeader = "The other server is not the one this copy is of: it was restored or set up again. To start the copy from nothing: bonito follow --again."
)

func (r *Replica) refuse(w *wire, why string) error {
	r.change(func(s *followState) { s.Refused = why })
	if err := r.save(); err != nil {
		return err
	}
	w.say(mRefuse, reason{Text: why})
	return &CopyRefused{why}
}

func (r *Replica) sendHashes(w *wire) error {
	f, err := os.Open(r.path(replicaFile))
	if errors.Is(err, fs.ErrNotExist) {
		return errors.Join(w.send(mHashesEnd), w.flush())
	} else if err != nil {
		return err
	}
	defer f.Close()
	piece := make([]byte, rangeBytes)
	var list []byte
	for {
		n, err := io.ReadFull(f, piece)
		if n > 0 {
			sum := sha256.Sum256(piece[:n])
			list = append(list, sum[:]...)
		}
		if len(list) >= perFrame*32 || err != nil && len(list) > 0 {
			if err := w.send(mHashes, list); err != nil {
				return err
			}
			list = list[:0]
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return errors.Join(w.send(mHashesEnd), w.flush())
		} else if err != nil {
			return err
		}
	}
}

// check refuses a round of a server that this copy should not follow.
func (r *Replica) check(head roundHead) string {
	ps := head.PageSize
	switch {
	case head.Schema > len(migrations):
		return newerLeader
	case r.st.Epoch != "" && head.Epoch != r.st.Epoch:
		return otherLeader
	case head.Count < r.st.Count:
		return "The other server is older than this copy, as if its data had been set back. To start the copy from nothing: bonito follow --again."
	case ps < 512 || ps > 1<<16 || ps&(ps-1) != 0 || head.Pages == 0 || head.Pages > maxPages || head.Epoch == "" || len(head.Epoch) > 100:
		return "The other server describes its database in a way that makes no sense."
	case r.st.PageSize != 0 && ps != r.st.PageSize && r.st.Whole:
		return "The other server changed the shape of its database. To start the copy from nothing: bonito follow --again."
	case head.Fill && r.st.Whole:
		return "The other server wants to fill a copy that is whole."
	}
	return ""
}

// room refuses what would leave the disk without space.
func (r *Replica) room(more int64) error {
	free, _, err := diskSpace(r.dir)
	if err == nil && more > 0 && uint64(more)+keepFree > free {
		return api.Errorf(api.CodeFull, "The server that holds the copy is out of disk space.")
	}
	return nil
}

func fileSize(name string) (int64, error) {
	info, err := os.Stat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

type incoming struct {
	head roundHead

	log     *os.File
	logSum  io.Writer
	logHash interface{ Sum([]byte) []byte }
	out     *bufio.Writer
	records uint32
	db      *os.File // while filling

	need    map[[32]byte]int64
	missing map[string]bool
	failed  error // the rest is read and dropped
}

// Windows cannot remove the log while its writer is open. Close it before
// applying or dropping the round, and defer the same call for early exits.
func (in *incoming) closeLog() error {
	if in.log == nil {
		return nil
	}
	err := in.log.Close()
	in.log = nil
	return err
}

// round takes one round, or one filling.
func (r *Replica) round(ctx context.Context, w *wire, head roundHead) error {
	if why := r.check(head); why != "" {
		return r.refuse(w, why)
	}
	size, err := fileSize(r.path(replicaFile))
	if err != nil {
		return err
	}
	in := &incoming{head: head, need: map[[32]byte]int64{}, missing: map[string]bool{}}
	for _, name := range r.st.Missing {
		in.missing[name] = true
	}
	// Whoever leads from here on is remembered before anything of it is kept.
	if r.st.Epoch == "" || r.st.Refused != "" {
		r.change(func(s *followState) { s.Epoch, s.Refused = head.Epoch, "" })
		if err := r.save(); err != nil {
			return err
		}
	}
	if head.Fill {
		r.change(func(s *followState) { s.PageSize, s.Pages = head.PageSize, head.Pages })
		if err := r.save(); err != nil {
			return err
		}
		if in.db, err = os.OpenFile(r.path(replicaFile), os.O_RDWR|os.O_CREATE, 0o600); err != nil {
			return err
		}
		defer in.db.Close()
		in.failed = r.room(int64(head.Pages)*int64(head.PageSize) - size)
	} else {
		defer in.closeLog()
		in.failed = r.startLog(in)
	}
	if err := w.send(mReady, []byte("{}")); err != nil {
		return err
	}

	sum := sha256.New()
	for ended := false; !ended; {
		kind, data, err := w.recv()
		if err != nil {
			return err
		}
		switch {
		case kind == mPages:
			sum.Write(data)
			if err := r.pages(in, data); err != nil {
				return err
			}
		case kind == mNames && !head.Fill:
			sum.Write(data)
			if err := r.names(ctx, in, data); err != nil {
				return err
			}
		case kind == mEnd:
			if !bytes.Equal(data, sum.Sum(nil)) {
				return errors.New("a round arrived damaged")
			}
			ended = true
		default:
			return errProtocol
		}
	}
	if head.Fill {
		if in.failed == nil {
			in.failed = flush(in.db)
		}
		if in.failed != nil {
			return r.drop(w, in.failed)
		}
		if err := w.send(mApplied, []byte("{}")); err != nil {
			return err
		}
		return w.flush()
	}
	if in.failed != nil {
		return r.drop(w, errors.Join(in.failed, in.closeLog()))
	}

	// What was lost on the other side is asked for again with each round.
	for name := range in.missing {
		if b, err := hex.DecodeString(name); err == nil && len(b) == 32 {
			if _, ok := in.need[[32]byte(b)]; !ok {
				in.need[[32]byte(b)] = -1
			}
		}
	}
	list := make([]byte, 0, perFrame*32)
	for _, h := range slices.Collect(maps.Keys(in.need)) {
		if list = append(list, h[:]...); len(list) == cap(list) {
			if err := w.send(mNeed, list); err != nil {
				return err
			}
			list = list[:0]
		}
	}
	if len(list) > 0 {
		if err := w.send(mNeed, list); err != nil {
			return err
		}
	}
	if err := w.send(mNeedEnd); err != nil {
		return err
	}
	gone, err := r.receiveBlocks(ctx, w, in)
	if err != nil {
		return err
	}
	if gone {
		if err := errors.Join(in.closeLog(), r.dropLog()); err != nil {
			return err
		}
		return w.say(mDropped, reason{})
	}
	if in.failed == nil {
		in.failed = r.sealLog(in)
	}
	if err := errors.Join(in.failed, in.closeLog()); err != nil {
		return r.drop(w, err)
	}
	if err := r.apply(); err != nil {
		var full *fullError
		if errors.As(err, &full) {
			return r.drop(w, full.err)
		}
		return err
	}
	if err := w.send(mApplied, []byte("{}")); err != nil {
		return err
	}
	if err := w.flush(); err != nil {
		return err
	}
	if err := r.sweep(ctx); err != nil && ctx.Err() == nil {
		r.logger().Warn("the copy could not remove the blocks that it does not use", "error", err)
	}
	return nil
}

// drop keeps what the copy has and says why the round was not taken.
func (r *Replica) drop(w *wire, cause error) error {
	if err := r.dropLog(); err != nil {
		return errors.Join(cause, err)
	}
	text := "The server that holds the copy could not write it. Its log says more."
	full := noSpace(cause) || api.CodeOf(cause) == api.CodeFull
	if full {
		text = "The server that holds the copy is out of disk space."
	}
	r.change(func(s *followState) { s.Refused = text })
	w.say(mDropped, reason{Text: text})
	return cause
}

func (r *Replica) dropLog() error { return removeAll(r.path(applyFile)) }

// The log of a round is: the magic, the length and JSON of its head, pages each
// behind its number, a zero, the length and JSON of what else the round says,
// and a sha256 of all of it. Only a log that ends like that counts.
func (r *Replica) startLog(in *incoming) error {
	f, err := os.OpenFile(r.path(applyFile), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	h := sha256.New()
	in.log, in.logHash = f, h
	in.out = bufio.NewWriterSize(f, 1<<20)
	in.logSum = io.MultiWriter(in.out, h)
	head, err := json.Marshal(in.head)
	if err != nil {
		return err
	}
	_, err = in.logSum.Write(append(binary.BigEndian.AppendUint32([]byte(logMagic), uint32(len(head))), head...))
	return err
}

func (r *Replica) pages(in *incoming, data []byte) error {
	ps := in.head.PageSize
	if len(data) < 4+ps || (len(data)-4)%ps != 0 {
		return errProtocol
	}
	first := binary.BigEndian.Uint32(data)
	n := uint32((len(data) - 4) / ps)
	if first == 0 || first > in.head.Pages || n > in.head.Pages-first+1 || in.records+n < in.records || in.records+n > in.head.Pages {
		return errProtocol
	}
	in.records += n
	if in.failed != nil {
		return nil
	}
	if err := r.step("page"); err != nil {
		in.failed = err
		return nil
	}
	if in.head.Fill {
		_, in.failed = in.db.WriteAt(data[4:], int64(first-1)*int64(ps))
		return nil
	}
	for i := range n {
		var pgno [4]byte
		binary.BigEndian.PutUint32(pgno[:], first+i)
		if _, err := in.logSum.Write(pgno[:]); err != nil {
			in.failed = err
			return nil
		}
		if _, err := in.logSum.Write(data[4+int(i)*ps : 4+int(i+1)*ps]); err != nil {
			in.failed = err
			return nil
		}
	}
	return nil
}

func (r *Replica) names(ctx context.Context, in *incoming, data []byte) error {
	if len(data) == 0 || len(data)%36 != 0 {
		return errProtocol
	}
	for ; len(data) > 0; data = data[36:] {
		h := [32]byte(data)
		size := int64(binary.BigEndian.Uint32(data[32:]))
		if size <= api.MaxInline || size > api.BlockSize {
			return errProtocol
		}
		has, err := r.blobs.Has(ctx, hex.EncodeToString(h[:]), size)
		if err != nil {
			return err
		}
		if !has {
			if len(in.need) >= maxNeed {
				return errProtocol
			}
			in.need[h] = size
		}
	}
	return nil
}

// receiveBlocks stores the blocks of a round. gone says that one of them is in
// no database any more, so the round cannot be applied.
func (r *Replica) receiveBlocks(ctx context.Context, w *wire, in *incoming) (gone bool, err error) {
	for {
		kind, data, err := w.recv()
		if err != nil {
			return false, err
		}
		if kind == mBlocksEnd {
			if len(in.need) > 0 && !gone {
				return false, errProtocol
			}
			return gone, nil
		}
		if len(data) < 32 {
			return false, errProtocol
		}
		h := [32]byte(data)
		size, wanted := in.need[h]
		if !wanted {
			return false, errProtocol
		}
		delete(in.need, h)
		name := hex.EncodeToString(h[:])
		switch kind {
		case mBlock:
			block := data[32:]
			if size >= 0 && int64(len(block)) != size || api.HashBlock(block) != name {
				return false, errors.New("a block arrived damaged")
			}
			if in.failed == nil {
				if in.failed = r.step("block"); in.failed == nil {
					// One that is there with the wrong content is replaced.
					in.failed = errors.Join(r.blobs.Delete(ctx, name), r.blobs.Put(ctx, name, block))
				}
			}
			delete(in.missing, name)
		case mMissing:
			in.missing[name] = true
		case mForget:
			delete(in.missing, name)
		case mGone:
			gone = true
		default:
			return false, errProtocol
		}
	}
}

func (r *Replica) sealLog(in *incoming) error {
	tail, err := json.Marshal(slices.Sorted(maps.Keys(in.missing)))
	if err != nil {
		return err
	}
	end := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 0), uint32(len(tail)))
	if _, err := in.logSum.Write(append(end, tail...)); err != nil {
		return err
	}
	if _, err := in.out.Write(in.logHash.Sum(nil)); err != nil {
		return err
	}
	if err := r.step("log-written"); err != nil {
		return err
	}
	if err := in.out.Flush(); err != nil {
		return err
	}
	if err := flush(in.log); err != nil {
		return err
	}
	if err := syncDir(r.dir); err != nil {
		return err
	}
	return r.step("log-synced")
}

// replay finishes the round in the log, or drops a log that was cut short.
func (r *Replica) replay() error {
	err := r.apply()
	var full *fullError
	if errors.As(err, &full) {
		// Nothing of it is written yet, so the old copy is whole without it.
		return r.dropLog()
	}
	return err
}

// fullError is a disk that has no room to grow the copy.
type fullError struct{ err error }

func (e *fullError) Error() string { return e.err.Error() }

var errCut = errors.New("the log is cut short")

// readLog reads a whole log and checks it, calling page for each page.
func readLog(name string, page func(pgno uint32, data []byte) error) (head roundHead, missing []string, err error) {
	f, err := os.Open(name)
	if err != nil {
		return head, nil, err
	}
	defer f.Close()
	sum := sha256.New()
	buffered := bufio.NewReaderSize(f, 1<<20)
	in := io.TeeReader(buffered, sum)
	cut := func(error) (roundHead, []string, error) { return head, nil, errCut }
	part := func(limit uint32) ([]byte, error) {
		var n [4]byte
		if _, err := io.ReadFull(in, n[:]); err != nil {
			return nil, err
		}
		size := binary.BigEndian.Uint32(n[:])
		if size > limit {
			return nil, errCut
		}
		data := make([]byte, size)
		_, err := io.ReadFull(in, data)
		return data, err
	}
	magic := make([]byte, len(logMagic))
	if _, err := io.ReadFull(in, magic); err != nil || string(magic) != logMagic {
		return cut(err)
	}
	data, err := part(maxSmallJSON)
	if err != nil || json.Unmarshal(data, &head) != nil || head.PageSize < 512 || head.PageSize > 1<<16 || head.Pages > maxPages {
		return cut(err)
	}
	one := make([]byte, head.PageSize)
	for {
		var n [4]byte
		if _, err := io.ReadFull(in, n[:]); err != nil {
			return cut(err)
		}
		pgno := binary.BigEndian.Uint32(n[:])
		if pgno == 0 {
			break
		}
		if _, err := io.ReadFull(in, one); err != nil || pgno > head.Pages {
			return cut(err)
		}
		if page != nil {
			if err := page(pgno, one); err != nil {
				return head, nil, err
			}
		}
	}
	if data, err = part(1 << 29); err != nil || json.Unmarshal(data, &missing) != nil {
		return cut(err)
	}
	want := sum.Sum(nil)
	got := make([]byte, len(want))
	if _, err := io.ReadFull(buffered, got); err != nil || !bytes.Equal(got, want) {
		return cut(err)
	}
	return head, missing, nil
}

// apply writes the pages of a sealed log into the copy. It can be done again
// after stopping anywhere.
func (r *Replica) apply() error {
	name := r.path(applyFile)
	head, missing, err := readLog(name, nil)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if errors.Is(err, errCut) {
		return r.dropLog()
	} else if err != nil {
		return err
	}
	f, err := os.OpenFile(r.path(replicaFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	size := int64(head.Pages) * int64(head.PageSize)
	if err := r.grow(f, info.Size(), size); err != nil {
		return &fullError{errors.Join(err, f.Truncate(info.Size()))}
	}
	if err := r.step("grown"); err != nil {
		return err
	}
	if _, _, err := readLog(name, func(pgno uint32, data []byte) error {
		if err := r.step("write"); err != nil {
			return err
		}
		_, err := f.WriteAt(data, int64(pgno-1)*int64(head.PageSize))
		return err
	}); err != nil {
		return err
	}
	if err := f.Truncate(size); err != nil {
		return err
	}
	if err := r.step("pages-written"); err != nil {
		return err
	}
	if err := flush(f); err != nil {
		return err
	}
	if err := r.step("db-synced"); err != nil {
		return err
	}
	r.change(func(s *followState) {
		s.Epoch, s.Count, s.PageSize, s.Pages = head.Epoch, head.Count, head.PageSize, head.Pages
		s.Whole, s.Last, s.Missing = true, r.now().UTC(), missing
	})
	if err := r.save(); err != nil {
		return err
	}
	if err := r.step("state-written"); err != nil {
		return err
	}
	if err := r.dropLog(); err != nil {
		return err
	}
	if err := syncDir(r.dir); err != nil {
		return err
	}
	return r.step("log-removed")
}

// grow takes the room for a larger database before any of it changes.
func (r *Replica) grow(f *os.File, from, to int64) error {
	if to <= from {
		return nil
	}
	if err := r.step("grow"); err != nil {
		return err
	}
	if err := r.room(to - from); err != nil {
		return err
	}
	zero := make([]byte, 1<<20)
	for at := from; at < to; at += int64(len(zero)) {
		if _, err := f.WriteAt(zero[:min(to-at, int64(len(zero)))], at); err != nil {
			return err
		}
	}
	return flush(f)
}

func (r *Replica) now() time.Time {
	if r.opt.Now != nil {
		return r.opt.Now()
	}
	return time.Now()
}

func (r *Replica) logger() *slog.Logger {
	if r.opt.Log != nil {
		return r.opt.Log
	}
	return slog.Default()
}

// reading opens the copy without writing anything beside it.
func (r *Replica) reading(ctx context.Context, fn func(q *conn) error) error {
	url := databaseURL(r.path(replicaFile))
	url = url[:strings.IndexByte(url, '?')] + "?immutable=1"
	return onDatabase(ctx, url, fn)
}

// sweep removes, once a day, the blocks that the copy's database does not have.
func (r *Replica) sweep(ctx context.Context) error {
	if r.now().Sub(r.swept) < sweepEvery {
		return nil
	}
	r.swept = r.now()
	return r.reading(ctx, func(q *conn) error {
		return r.blobs.List(ctx, func(name string, _ int64) error {
			var one int
			found, err := q.get(`SELECT 1 FROM blocks WHERE hash = ?`, []any{raw(name)}, &one)
			if err != nil || found {
				return err
			}
			return r.blobs.Delete(ctx, name)
		})
	})
}

// lead is the end of a move: the old server has recorded that it moved here.
func (r *Replica) lead(ctx context.Context, w *wire, id string) error {
	take := r.st.Take
	if take == nil {
		if !r.st.Whole {
			return r.refuse(w, "The copy is not complete, so this server cannot take over.")
		}
		var frozen *movedRow
		if err := r.reading(ctx, func(q *conn) error {
			var err error
			_, frozen, err = q.stopped()
			return err
		}); err != nil {
			return err
		}
		if frozen == nil || frozen.ID != id {
			return r.refuse(w, "This copy does not have the last round of that move.")
		}
		take = &takeOver{ID: id, Led: true, Place: r.opt.Place}
		r.change(func(s *followState) { s.Take = take })
		if err := r.save(); err != nil {
			return err
		}
		if err := r.step("take-recorded"); err != nil {
			return err
		}
	} else if take.ID != id {
		return r.refuse(w, "This server is taking over after another move.")
	}
	if err := r.finish(ctx); err != nil {
		return err
	}
	if err := w.say(mLeading, struct{}{}); err != nil {
		return errors.Join(ErrLeads, err)
	}
	return ErrLeads
}

// TakeOver puts this copy in charge, for when the server it follows is lost. It
// can be called again after stopping anywhere. The Replica is closed after it,
// and Open takes the folder. That other server must not run again.
func (r *Replica) TakeOver(ctx context.Context, place Settings) error {
	defer r.interrupt()()
	if err := r.held(); err != nil {
		return err
	}
	if r.st.Take == nil {
		if err := r.replay(); err != nil {
			return err
		}
		if !r.st.Whole {
			return errors.New("the copy is not complete, so it cannot take over")
		}
		r.change(func(s *followState) { s.Take = &takeOver{ID: newID("tak"), Place: place} })
		if err := r.save(); err != nil {
			return err
		}
		if err := r.step("take-recorded"); err != nil {
			return err
		}
	}
	return r.finish(ctx)
}

// jump moves the numbers of all drives past any that was given out in a time
// that this data does not know of.
func jump(q *conn) error {
	// Carry a review request along only if it still names the current draft.
	if err := q.exec(`UPDATE drafts SET creator = CAST(json_set(CAST(creator AS TEXT), '$.asked.seq', (SELECT seq + ? FROM drives d WHERE d.n = drafts.n)) AS BLOB)
		WHERE CAST(creator AS TEXT) ->> '$.asked.seq' = (SELECT seq FROM drives d WHERE d.n = drafts.n)`, int64(seqJump)); err != nil {
		return err
	}
	// A draft that has all of its drive still does.
	if err := q.exec(`UPDATE drafts SET synced = synced + ? WHERE synced = (SELECT seq FROM drives p WHERE p.n = drafts.parent)`, int64(seqJump)); err != nil {
		return err
	}
	return q.exec(`UPDATE drives SET seq = seq + ?1, jumped = seq + ?1`, int64(seqJump))
}

// finish turns the copy into the database of a server, step by step.
func (r *Replica) finish(ctx context.Context) error {
	copied, err := there(r.path(replicaFile))
	if err != nil {
		return err
	}
	if copied {
		if err := onDatabase(ctx, databaseURL(r.path(replicaFile)), func(q *conn) error {
			if err := q.exec("BEGIN IMMEDIATE"); err != nil {
				return err
			}
			if err := r.settle(q); err != nil {
				return errors.Join(err, q.exec("ROLLBACK"))
			}
			if err := r.step("changed"); err != nil {
				return errors.Join(err, q.exec("ROLLBACK"))
			}
			if err := q.exec("COMMIT"); err != nil {
				return err
			}
			if err := r.step("committed"); err != nil {
				return err
			}
			var busy, frames, done int
			if _, err := q.get(`PRAGMA wal_checkpoint(TRUNCATE)`, nil, &busy, &frames, &done); err != nil {
				return err
			}
			if busy != 0 {
				return errors.New("the copy is in use")
			}
			return nil
		}); err != nil {
			return err
		}
		if err := r.step("checkpointed"); err != nil {
			return err
		}
		// Nothing of another database may be taken for the log of this one.
		if err := removeAll(r.path(replicaFile+"-wal"), r.path(replicaFile+"-shm"), r.path(databaseFile+"-wal"), r.path(databaseFile+"-shm")); err != nil {
			return err
		}
		if err := syncFile(r.path(replicaFile)); err != nil {
			return err
		}
		if err := os.Rename(r.path(replicaFile), r.path(databaseFile)); err != nil {
			return err
		}
		if err := syncDir(r.dir); err != nil {
			return err
		}
		if err := r.step("renamed"); err != nil {
			return err
		}
	} else if found, err := there(r.path(databaseFile)); err != nil || !found {
		return errors.Join(err, errors.New("there is no copy here to take over with"))
	}
	if err := errors.Join(os.RemoveAll(r.path("index")), removeAll(r.path(applyFile), r.path(claimFile), r.path(followFile)), syncDir(r.dir)); err != nil {
		return err
	}
	return r.release()
}

// settle changes what is different about a server that leads from here. It does
// so once, however often it is asked.
func (r *Replica) settle(q *conn) error {
	take := r.st.Take
	var done string
	if _, err := q.get(`SELECT value FROM meta WHERE key = 'took'`, nil, &done); err != nil || done == take.ID {
		return err
	}
	const set = `INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`
	if err := q.exec(discardBrowserSetup + `DELETE FROM meta WHERE key IN ('bucket', 'bucket_id', 'share', 'freeze', 'moved', 'led')`); err != nil {
		return err
	}
	if r.st.Bucket != "" {
		if err := q.exec(set, "bucket", r.st.Bucket); err != nil {
			return err
		}
		if err := q.exec(set, "bucket_id", r.st.BucketID); err != nil {
			return err
		}
	}
	if take.Place.Share != "" {
		if err := q.exec(set, "share", take.Place.Share); err != nil {
			return err
		}
	}
	if take.Led {
		if err := q.exec(set, "led", take.ID); err != nil {
			return err
		}
	} else {
		// What lets another server be copied from here is not kept.
		if err := q.exec(`DELETE FROM meta WHERE key LIKE 'copy:%'`); err != nil {
			return err
		}
		if err := q.exec(`UPDATE meta SET value = lower(hex(randomblob(8))) WHERE key = 'epoch'`); err != nil {
			return err
		}
		if err := jump(q); err != nil {
			return err
		}
	}
	for _, name := range r.st.Missing {
		for _, text := range []string{
			`DELETE FROM uploads WHERE hash = ?`,
			`INSERT INTO lost (hash) SELECT hash FROM blocks WHERE hash = ? ON CONFLICT DO NOTHING`,
		} {
			if err := q.exec(text, raw(name)); err != nil {
				return err
			}
		}
	}
	if take.Place.EndAgentTokens {
		var ids []string
		if err := q.each(`SELECT id FROM tokens WHERE kind IN (?, ?)`, []any{api.AgentToken, api.SandboxToken}, func(rows *sql.Rows) (bool, error) {
			var id string
			err := rows.Scan(&id)
			ids = append(ids, id)
			return true, err
		}); err != nil {
			return err
		}
		t := &txn{conn: q}
		for _, id := range ids {
			if _, err := t.endToken(id, api.AgentToken); err != nil {
				return err
			}
		}
	}
	return q.exec(set, "took", take.ID)
}
