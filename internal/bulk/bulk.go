// Package bulk sends many files to a drive in few commits.
package bulk

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"iter"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"
	"golang.org/x/sync/singleflight"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/names"
)

// Source is the content of one file. If it also has Stat, as *os.File does, a
// change made while it is read is noticed even when the size stays the same.
type Source interface {
	io.ReaderAt
	io.Closer
}

// File is one file to put.
type File struct {
	Path    string // on the drive
	Size    int64  // as last seen; Source's Stat wins
	Exec    bool
	ModTime time.Time // zero means now
	Base    int64     // as in api.Op; 0 means nothing is there
	Open    func() (Source, error)
}

// Options adjust Send. The zero value is ready to use.
type Options struct {
	Message, Session string
	Reads            []api.Read
	OnConflict       api.OnConflict
	Parallel         int           // small files read at once; 0 means 16
	Commits          int           // commits at once; 0 means 2, the most a server takes from one token
	MaxOps           int           // files in one commit; 0 means api.MaxOps
	MaxBytes         int           // inline bytes in one commit; 0 means 8 MiB
	Patience         time.Duration // how long to go on retrying an unreachable server; 0 means 1 minute
	StopOnRefusal    bool          // stop at the first file that is refused, instead of going on
	Progress         func(Progress)
	Report           func(File, api.OpResult) // once for each file the server has
}

// Progress counts only what the server has confirmed. Bytes includes blocks
// already sent for files whose commit is still to come.
type Progress struct {
	Files, Refused int
	Bytes          int64
	NoAnswer       bool // the server is gone for now, and Send goes on trying
}

// Refusal is a file that was not sent.
type Refusal struct {
	File File
	Err  error
}

// Result says what the server has. It is meaningful also when Send fails.
type Result struct {
	Files     int // confirmed, Unchanged among them
	Unchanged int
	Bytes     int64
	Commits   int
	Refused   []Refusal
}

const (
	defaultBytes = 8 << 20
	// opWeight is what a file costs of the memory budget besides its content.
	opWeight = 1 << 10
	// bigSlots bounds simultaneous block transfers, one block per slot.
	bigSlots = 12
)

type job struct {
	file    File
	weight  int64 // held of the inline budget
	content *api.Content
	mod     time.Time
	sent    int64 // bytes of blocks the server took before the commit
	err     error
	done    chan struct{}
}

type run struct {
	d      api.Drive
	opt    Options
	limit  int64
	stop   context.CancelCauseFunc
	budget *semaphore.Weighted
	big    *semaphore.Weighted

	mu        sync.Mutex // guards the fields below and calls of Progress and Report
	result    Result
	progress  Progress
	known     knownBlocks
	checking  *singleflight.Group
	uploading map[string]chan struct{}
}

// Send puts files on the drive, in the order given except that large files are
// committed when their blocks have arrived. A file that is refused is listed in
// the result and the others go on. An error means that not every file was
// tried. Paths must differ from each other.
//
// Memory holds at most 4*MaxBytes + 4 MiB of small files, the encoded form of
// the commits on their way, and 48 MiB of blocks of large files.
func Send(ctx context.Context, d api.Drive, files iter.Seq2[File, error], opt Options) (Result, error) {
	if opt.Parallel <= 0 {
		opt.Parallel = 16
	}
	if opt.Commits <= 0 {
		opt.Commits = 2
	}
	if opt.MaxOps <= 0 || opt.MaxOps > api.MaxOps {
		opt.MaxOps = api.MaxOps
	}
	if opt.MaxBytes <= 0 {
		opt.MaxBytes = defaultBytes
	}
	if opt.Patience == 0 {
		opt.Patience = time.Minute
	}
	if len(opt.Message) > 10000 || len(opt.Session) > 200 {
		return Result{}, api.Errorf(api.CodeInvalid, "A session can be 200 bytes long and a message 10000.")
	}
	r := &run{
		d: d, opt: opt,
		budget:    semaphore.NewWeighted(4*int64(opt.MaxBytes) + 4<<20),
		big:       semaphore.NewWeighted(bigSlots),
		known:     knownBlocks{},
		checking:  new(singleflight.Group),
		uploading: map[string]chan struct{}{},
	}
	info, err := d.Info(ctx)
	if err != nil {
		return r.result, err
	}
	if !info.Write {
		return r.result, api.Errorf(api.CodeForbidden, "This access is read only.")
	}
	r.limit = info.Limits.MaxFileSize

	inner, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	r.stop = stop

	var (
		queue   = make(chan *job, api.MaxOps) // small files, in order
		work    = make(chan *job)
		large   = make(chan *job, api.MaxOps)
		ready   = make(chan *job)
		batches = make(chan []*job)
		all     sync.WaitGroup
		uploads sync.WaitGroup
	)
	all.Go(func() { r.produce(inner, files, queue, work, large) })
	for range opt.Parallel {
		all.Go(func() {
			for j := range work {
				r.take(inner, j)
				close(j.done)
			}
		})
	}
	for range bigSlots {
		uploads.Go(func() {
			for j := range large {
				r.take(inner, j)
				select {
				case ready <- j:
				case <-inner.Done():
				}
			}
		})
	}
	all.Go(func() { uploads.Wait(); close(ready) })
	for range opt.Commits {
		all.Go(func() {
			for batch := range batches {
				r.commit(inner, batch)
				for _, j := range batch {
					r.budget.Release(j.weight)
				}
			}
		})
	}
	r.pack(inner, queue, ready, batches)
	close(batches)
	all.Wait()
	if cause := context.Cause(inner); cause != nil {
		return r.result, cause
	}
	return r.result, nil
}

// produce hands every file to whoever reads it.
func (r *run) produce(ctx context.Context, files iter.Seq2[File, error], queue, work, large chan *job) {
	defer close(queue)
	defer close(work)
	defer close(large)
	for f, err := range files {
		if err != nil {
			r.stop(err)
			return
		}
		j := &job{file: f, done: make(chan struct{})}
		to := []chan *job{large}
		if f.Size <= api.MaxInline {
			j.weight = max(f.Size, 0) + opWeight
			if r.budget.Acquire(ctx, j.weight) != nil {
				return
			}
			to = []chan *job{queue, work}
		}
		for _, c := range to {
			select {
			case c <- j:
			case <-ctx.Done():
				return
			}
		}
	}
}

// pack fills commits until there is nothing left or ctx ends.
func (r *run) pack(ctx context.Context, queue, ready <-chan *job, batches chan<- []*job) {
	var batch []*job
	size := 0
	flush := func() {
		if len(batch) == 0 {
			return
		}
		select {
		case batches <- batch:
		case <-ctx.Done():
		}
		batch, size = nil, 0
	}
	add := func(j *job) {
		if j.err != nil {
			r.refuse(ctx, j, j.err)
			r.budget.Release(j.weight)
			return
		}
		if len(batch) == r.opt.MaxOps || len(batch) > 0 && size+len(j.content.Inline) > r.opt.MaxBytes {
			flush()
		}
		batch = append(batch, j)
		size += len(j.content.Inline)
	}
	var head *job
	for queue != nil || ready != nil || head != nil {
		next, headDone := queue, (chan struct{})(nil)
		if head != nil {
			next, headDone = nil, head.done
		}
		select {
		case j, ok := <-next:
			if !ok {
				queue = nil
			}
			head = j
		case <-headDone:
			if ctx.Err() != nil {
				return
			}
			add(head)
			head = nil
		case j, ok := <-ready:
			if !ok {
				ready = nil
			} else if ctx.Err() == nil {
				add(j)
			}
		case <-ctx.Done():
			return
		}
	}
	flush()
}

var errChanged = api.Errorf(api.CodeInvalid, "The file kept changing while it was read. Run the command again when it is at rest.")

// take reads a file, and sends its blocks if it is large. It sets content or err.
func (r *run) take(ctx context.Context, j *job) {
	j.content = nil
	for try := range 3 {
		if try > 0 {
			select {
			case <-time.After(100 * time.Millisecond):
			case <-ctx.Done():
			}
		}
		changed, err := r.read(ctx, j)
		if ctx.Err() != nil {
			j.err = ctx.Err()
			return
		}
		if !changed {
			j.err = err
			if err != nil && fatal(err) {
				r.stop(err)
			}
			return
		}
		j.err = errChanged
	}
	j.content = nil
}

func (r *run) read(ctx context.Context, j *job) (changed bool, err error) {
	src, err := j.file.Open()
	if err != nil {
		return false, err
	}
	defer src.Close()
	stat := func() (int64, time.Time, bool) {
		s, ok := src.(interface{ Stat() (fs.FileInfo, error) })
		if !ok {
			return 0, time.Time{}, false
		}
		info, err := s.Stat()
		if err != nil {
			return 0, time.Time{}, false
		}
		return info.Size(), info.ModTime(), true
	}
	size, mod := j.file.Size, j.file.ModTime
	now, at, known := stat()
	if known {
		size, mod = now, at
	}
	if r.limit > 0 && size > r.limit {
		return false, api.Errorf(api.CodeTooLarge, "The file has %d bytes. Files here can have at most %d.", size, r.limit)
	}
	if size > api.MaxInline {
		slots := min(api.BlockCount(size), 6)
		if err := r.big.Acquire(ctx, slots); err != nil {
			return false, err
		}
		defer r.big.Release(slots)
	}
	var content *api.Content
	err = r.retry(ctx, func() (err error) {
		content, err = client.Upload(ctx, counter{r.d, r, j, size}, src, size)
		return err
	})
	if after, at2, ok := stat(); known && ok && (after != size || !at2.Equal(mod)) {
		return true, nil
	}
	if n, _ := src.ReadAt(make([]byte, 1), size); n > 0 {
		return true, nil
	}
	if api.CodeOf(err) == api.CodeInvalid {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	j.content, j.mod = content, mod
	return false, nil
}

// transient reports a failure that may pass if the same request is sent again.
func transient(err error) bool {
	var refusal *api.Error
	if !errors.As(err, &refusal) {
		return false
	}
	switch refusal.Code {
	case api.CodeUnavailable, api.CodeRateLimited, api.CodeInternal:
		return true
	}
	return false
}

// fatal reports a refusal that would meet every other file too.
func fatal(err error) bool {
	var refusal *api.Error
	if !errors.As(err, &refusal) {
		return false
	}
	switch refusal.Code {
	case api.CodeInvalid, api.CodeBadName, api.CodeStale, api.CodeExists, api.CodeTooLarge, api.CodeForbidden, api.CodeMissing:
		return false
	}
	return true
}

func (r *run) retry(ctx context.Context, do func() error) error {
	var since time.Time
	for pause := 100 * time.Millisecond; ; pause = min(2*pause, 2*time.Second) {
		err := do()
		r.heard(err)
		if err == nil || !transient(err) {
			return err
		}
		if since.IsZero() {
			since = time.Now()
		}
		if time.Since(since) >= r.opt.Patience {
			return err
		}
		select {
		case <-time.After(pause):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// heard notes whether the server answered.
func (r *run) heard(err error) {
	var refusal *api.Error
	gone := errors.As(err, &refusal) && refusal.NoAnswer
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.progress.NoAnswer != gone {
		r.progress.NoAnswer = gone
		r.tell()
	}
}

// commit puts a batch. When the server refuses one file of it, that file is left
// out and the rest is sent again.
func (r *run) commit(ctx context.Context, batch []*job) {
	// A commit that has left is waited for, so that the counts are true after a
	// cancel.
	send, done := context.WithCancel(context.WithoutCancel(ctx))
	defer done()
	defer context.AfterFunc(ctx, func() { time.AfterFunc(15*time.Second, done) })()

	batch = append([]*job(nil), batch...)
	key, resent, refused := api.NewKey(), false, 0
	for len(batch) > 0 && ctx.Err() == nil {
		req := api.CommitRequest{Key: key, Message: r.opt.Message, Session: r.opt.Session, Reads: r.opt.Reads}
		ready := batch[:0:0]
		for _, j := range batch {
			// JSON would turn bytes that are not UTF-8 into another name.
			if _, err := names.Clean(j.file.Path); err != nil {
				r.refuse(ctx, j, err)
				if ctx.Err() != nil {
					return
				}
				continue
			}
			op := api.Op{Kind: api.OpPut, Path: j.file.Path, Base: j.file.Base, Content: j.content, Exec: j.file.Exec, OnConflict: r.opt.OnConflict}
			if !j.mod.IsZero() {
				op.ModTime = &j.mod
			}
			req.Ops = append(req.Ops, op)
			ready = append(ready, j)
		}
		if batch = ready; len(batch) == 0 {
			return
		}
		var result api.CommitResult
		err := r.retry(ctx, func() (err error) {
			result, err = r.d.Commit(send, req)
			return err
		})
		if err == nil {
			r.confirm(batch, result)
			return
		}
		if ctx.Err() != nil {
			return
		}
		var refusal *api.Error
		if !errors.As(err, &refusal) || fatal(err) || refusal.Op < 0 || refusal.Op >= len(batch) {
			r.stop(err)
			return
		}
		switch {
		case refusal.Code == api.CodeMissing && !resent:
			// Blocks that waited too long for their commit are cleaned away.
			resent = true
			key = api.NewKey()
			// The retry must not join a probe started before this refusal.
			r.mu.Lock()
			r.known = knownBlocks{}
			r.checking = new(singleflight.Group)
			r.mu.Unlock()
			kept := batch[:0:0]
			for _, j := range batch {
				if len(j.content.Blocks) > 0 {
					r.take(ctx, j)
				}
				if j.err != nil {
					r.refuse(ctx, j, j.err)
				} else {
					kept = append(kept, j)
				}
			}
			batch = kept
		case refusal.Code == api.CodeForbidden:
			if info, err := r.d.Info(send); err != nil || !info.Write {
				r.stop(refusal)
				return
			}
			fallthrough
		default:
			r.refuse(ctx, batch[refusal.Op], refusal)
			batch = append(batch[:refusal.Op], batch[refusal.Op+1:]...)
			key = api.NewKey()
			// Many refusals would each send the whole batch once more.
			if refused++; refused >= 4 && len(batch) > 1 {
				r.commit(ctx, batch[:len(batch)/2])
				r.commit(ctx, batch[len(batch)/2:])
				return
			}
		}
	}
}

func (r *run) confirm(batch []*job, result api.CommitResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.result.Commits++
	for i, j := range batch {
		r.result.Files++
		r.result.Bytes += j.content.Size
		r.progress.Files++
		r.progress.Bytes += j.content.Size - j.sent
		if i < len(result.Results) {
			if result.Results[i].Outcome == api.Unchanged {
				r.result.Unchanged++
			}
			if r.opt.Report != nil {
				r.opt.Report(j.file, result.Results[i])
			}
		}
	}
	r.tell()
}

func (r *run) refuse(ctx context.Context, j *job, err error) {
	if ctx.Err() != nil && errors.Is(err, context.Canceled) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.result.Refused = append(r.result.Refused, Refusal{j.file, err})
	r.progress.Refused++
	r.progress.Bytes -= j.sent
	r.tell()
	if r.opt.StopOnRefusal {
		r.stop(err)
	}
}

func (r *run) tell() {
	if r.opt.Progress != nil {
		r.opt.Progress(r.progress)
	}
}
