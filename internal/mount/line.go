package mount

import (
	"context"
	"io"
	"sync"

	"github.com/bonito-labs/drive/internal/api"
)

// line is a drive that is connected when it is first needed, and again after
// the server refused the sign-in.
type line struct {
	connect func(ctx context.Context) (api.Drive, error)

	mu    sync.Mutex
	drive api.Drive
	me    api.Me // zero while not known
}

func (l *line) open(ctx context.Context) (api.Drive, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.drive != nil {
		return l.drive, nil
	}
	d, err := l.connect(ctx)
	if err != nil {
		return nil, err
	}
	l.me = accountOf(ctx, d)
	l.drive = d
	return d, nil
}

func accountOf(ctx context.Context, d api.Drive) api.Me {
	if account, ok := d.(interface {
		Me(ctx context.Context) (api.Me, error)
	}); ok {
		if me, err := account.Me(ctx); err == nil {
			return me
		}
	}
	return api.Me{}
}

// Retry a failed account lookup before judging whether incoming saves are ours.
func (l *line) retryAccount(ctx context.Context, d api.Drive) {
	l.mu.Lock()
	needed := l.drive == d && l.me.User.ID == ""
	l.mu.Unlock()
	if !needed {
		return
	}
	me := accountOf(ctx, d)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.drive == d && l.me.User.ID == "" {
		l.me = me
	}
}

// own checks the account and token label and kind. Other sessions can share them.
func (l *line) own(a api.Actor) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return a.User != "" && a.User == l.me.User.ID && a.Label == l.me.Token.Label && a.Kind == l.me.Token.Kind
}

func over[T any](ctx context.Context, l *line, do func(api.Drive) (T, error)) (T, error) {
	d, err := l.open(ctx)
	if err != nil {
		var none T
		return none, err
	}
	out, err := do(d)
	if api.CodeOf(err) == api.CodeUnauthorized {
		l.mu.Lock()
		if l.drive == d {
			l.drive = nil
			l.me = api.Me{}
		}
		l.mu.Unlock()
	}
	return out, err
}

func (l *line) Info(ctx context.Context) (api.DriveInfo, error) {
	return over(ctx, l, func(d api.Drive) (api.DriveInfo, error) { return d.Info(ctx) })
}

func (l *line) StatID(ctx context.Context, id string) (api.Entry, error) {
	return over(ctx, l, func(d api.Drive) (api.Entry, error) { return d.StatID(ctx, id) })
}

func (l *line) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	return over(ctx, l, func(d api.Drive) (api.EntryPage, error) {
		l.retryAccount(ctx, d)
		return d.List(ctx, opt)
	})
}

func (l *line) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	return over(ctx, l, func(d api.Drive) (api.Manifest, error) { return d.Manifest(ctx, id, rev) })
}

func (l *line) ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	return over(ctx, l, func(d api.Drive) (io.ReadCloser, error) { return d.ReadBlock(ctx, hash, offset, length) })
}

func (l *line) MissingBlocks(ctx context.Context, hashes []string) ([]string, error) {
	return over(ctx, l, func(d api.Drive) ([]string, error) { return d.MissingBlocks(ctx, hashes) })
}

func (l *line) PutBlock(ctx context.Context, hash string, data []byte) error {
	_, err := over(ctx, l, func(d api.Drive) (struct{}, error) { return struct{}{}, d.PutBlock(ctx, hash, data) })
	return err
}

func (l *line) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	return over(ctx, l, func(d api.Drive) (api.CommitResult, error) { return d.Commit(ctx, req) })
}

func (l *line) Changes(ctx context.Context, after int64, limit int) (api.ChangePage, error) {
	return over(ctx, l, func(d api.Drive) (api.ChangePage, error) {
		l.retryAccount(ctx, d)
		return d.Changes(ctx, after, limit)
	})
}

func (l *line) Watch(ctx context.Context, after int64) (<-chan int64, error) {
	return over(ctx, l, func(d api.Drive) (<-chan int64, error) { return d.Watch(ctx, after) })
}

func (l *line) SettleHold(ctx context.Context, id string, approve bool, mark string) (api.HoldResult, error) {
	return over(ctx, l, func(d api.Drive) (api.HoldResult, error) { return d.SettleHold(ctx, id, approve, mark) })
}

func (l *line) Holds(ctx context.Context) ([]api.Hold, error) {
	return over(ctx, l, func(d api.Drive) ([]api.Hold, error) { return d.Holds(ctx) })
}

func (l *line) ReadBlocks(ctx context.Context, hashes []string) ([][]byte, error) {
	return over(ctx, l, func(d api.Drive) ([][]byte, error) { return api.ReadBlocks(ctx, d, hashes) })
}
