package client

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

type remote struct {
	c    *conn
	path string
}

// values builds a query from name and value pairs, leaving out empty and zero ones.
func values(pairs ...any) url.Values {
	q := url.Values{}
	for i := 0; i < len(pairs); i += 2 {
		var s string
		switch v := pairs[i+1].(type) {
		case string:
			s = v
		case int:
			if v != 0 {
				s = strconv.Itoa(v)
			}
		case int64:
			if v != 0 {
				s = strconv.FormatInt(v, 10)
			}
		case bool:
			if v {
				s = "true"
			}
		}
		if s != "" {
			q.Set(pairs[i].(string), s)
		}
	}
	return q
}

func (d *remote) Info(ctx context.Context) (api.DriveInfo, error) {
	return fetch[api.DriveInfo](ctx, d.c, get(d.path, nil))
}

func (d *remote) Stat(ctx context.Context, path string) (api.Entry, error) {
	return fetch[api.Entry](ctx, d.c, get(d.path+"/stat", url.Values{"path": {path}}))
}

func (d *remote) StatID(ctx context.Context, id string) (api.Entry, error) {
	return fetch[api.Entry](ctx, d.c, get(d.path+"/stat", url.Values{"id": {id}}))
}

func (d *remote) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	return fetch[api.EntryPage](ctx, d.c, get(d.path+"/entries", values(
		"folder", opt.Folder, "recursive", opt.Recursive, "glob", opt.Glob, "deleted", opt.Deleted, "gone", opt.Gone,
		"as_of", opt.AsOf, "cursor", opt.Cursor, "limit", opt.Limit)))
}

func (d *remote) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	req := get(d.path+"/manifest", values("id", id, "rev", rev))
	req.download = true
	return fetch[api.Manifest](ctx, d.c, req)
}

func (d *remote) ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	body, err := d.openBlock(ctx, hash, offset, length, time.Time{})
	if err != nil {
		return nil, err
	}
	b := &block{ReadCloser: body, ctx: ctx, d: d, hash: hash, offset: offset, length: length}
	if offset == 0 && length == -1 {
		b.sum = sha256.New()
	}
	return b, nil
}

func (d *remote) openBlock(ctx context.Context, hash string, offset, length int64, until time.Time) (io.ReadCloser, error) {
	q := url.Values{"offset": {strconv.FormatInt(offset, 10)}, "length": {strconv.FormatInt(length, 10)}}
	req := get(d.path+"/blocks/"+seg(hash), q)
	req.download, req.until = true, until
	var body io.ReadCloser
	err := d.c.call(ctx, req, func(resp *http.Response) (bool, error) {
		if !hasType(resp, "application/octet-stream") {
			return false, d.c.foreign(resp.StatusCode)
		}
		body = &counted{resp.Body, length}
		return true, nil
	})
	return body, err
}

// maxStuck is how many replies in a row may break off without a new byte.
const maxStuck = 5

// block is the body of a block read. When the connection drops, it asks for the
// rest. A whole block is checked against its name.
type block struct {
	io.ReadCloser
	ctx            context.Context
	d              *remote
	hash           string
	offset, length int64
	sum            hash.Hash // nil when only part was asked for
	got            int64
	stuck          int
}

func (b *block) Read(p []byte) (int, error) {
	var until time.Time
	for {
		n, err := b.ReadCloser.Read(p)
		if b.sum != nil {
			b.sum.Write(p[:n])
		}
		if n > 0 {
			b.got += int64(n)
			b.stuck = 0
		}
		switch {
		case err == nil:
			return n, nil
		case err == io.EOF:
			if b.sum != nil && !b.whole() {
				return n, damaged()
			}
			return n, err
		case b.ctx.Err() != nil:
			return n, b.ctx.Err()
		case b.got == b.length || b.sum != nil && b.whole():
			return n, io.EOF // Only the end of the reply was lost.
		}
		if until.IsZero() && errors.Is(err, errStalled) {
			until = afterStall()
		}
		if err := b.resume(err, until); err != nil {
			return n, err
		}
		if n > 0 {
			return n, nil
		}
	}
}

func (b *block) whole() bool { return hex.EncodeToString(b.sum.Sum(nil)) == b.hash }

// resume replaces a reply that broke off or went silent with one that starts at
// the next byte. After silence it keeps asking until then.
func (b *block) resume(cause error, until time.Time) error {
	c, tries := b.d.c, maxStuck
	if c.patience < 0 {
		tries = 1 // The caller retries, but one drop should not cost it what is here.
	}
	stalled := errors.Is(cause, errStalled)
	if stalled && time.Now().After(until) || !stalled && b.stuck == tries {
		return c.unreachable(cause, false)
	}
	b.ReadCloser.Close()
	pause := firstPause << b.stuck
	if stalled {
		pause = firstPause
	} else {
		b.stuck++
	}
	select {
	case <-time.After(pause/2 + rand.N(pause/2)):
	case <-b.ctx.Done():
		return b.ctx.Err()
	}
	length := b.length
	if length >= 0 {
		length -= b.got
	}
	body, err := b.d.openBlock(b.ctx, b.hash, b.offset+b.got, length, until)
	if err != nil {
		return err
	}
	b.ReadCloser = body
	return nil
}

func damaged() error {
	return api.Errorf(api.CodeInternal, "Part of the file came back damaged or cut short. Try again.")
}

func (d *remote) MissingBlocks(ctx context.Context, hashes []string) ([]string, error) {
	out, err := post[struct {
		Missing []string `json:"missing"`
	}](ctx, d.c, d.path+"/blocks/missing", map[string][]string{"hashes": hashes}, true)
	return out.Missing, err
}

func (d *remote) PutBlock(ctx context.Context, hash string, data []byte) error {
	return d.c.roundTrip(ctx, request{
		method: http.MethodPut, path: d.path + "/blocks/" + seg(hash), body: data,
		contentType: "application/octet-stream", repeatable: true,
	}, nil)
}

func (d *remote) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	// Without a key the server refuses the commit, so sending it again is still safe.
	return post[api.CommitResult](ctx, d.c, d.path+"/commits", req, true)
}

func (d *remote) CommitAt(ctx context.Context, seq int64) (api.Commit, error) {
	return fetch[api.Commit](ctx, d.c, get(d.path+"/commits/"+strconv.FormatInt(seq, 10), nil))
}

func (d *remote) Holds(ctx context.Context) ([]api.Hold, error) {
	out, err := fetch[struct {
		Holds []api.Hold `json:"holds"`
	}](ctx, d.c, get(d.path+"/holds", nil))
	return out.Holds, err
}

func (d *remote) Held(ctx context.Context, id string) (api.HeldDetail, error) {
	return fetch[api.HeldDetail](ctx, d.c, get(d.path+"/holds/"+seg(id), nil))
}

func (d *remote) Rules(ctx context.Context) (api.Rules, error) {
	return fetch[api.Rules](ctx, d.c, get(d.path+"/rules", nil))
}

func (d *remote) SetRules(ctx context.Context, rules api.Rules) (api.Rules, error) {
	req, err := send(http.MethodPut, d.path+"/rules", rules)
	if err != nil {
		return api.Rules{}, err
	}
	return fetch[api.Rules](ctx, d.c, req)
}

func (d *remote) SettleHold(ctx context.Context, id string, approve bool, mark string) (api.HoldResult, error) {
	return post[api.HoldResult](ctx, d.c, d.path+"/holds/"+seg(id), map[string]any{"approve": approve, "mark": mark}, false)
}

func (d *remote) Changes(ctx context.Context, after int64, limit int) (api.ChangePage, error) {
	return fetch[api.ChangePage](ctx, d.c, get(d.path+"/changes", values("after", after, "limit", limit)))
}

func (d *remote) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	until, since := "", ""
	if opt.Until != nil {
		// Converting a local date to UTC can take it outside the four-digit
		// years of RFC 3339. No commit is earlier or later than those years.
		t := opt.Until.UTC()
		if t.Year() < 0 {
			until = "0000-01-01T00:00:00Z"
		} else if t.Year() <= 9999 {
			until = t.Format(time.RFC3339Nano)
		}
	}
	if opt.Since != nil {
		t := opt.Since.UTC()
		if t.Year() > 9999 {
			since = "9999-12-31T23:59:59Z"
		} else if t.Year() >= 0 {
			since = t.Format(time.RFC3339Nano)
		}
	}
	return fetch[api.ChangePage](ctx, d.c, get(d.path+"/history", values(
		"path", opt.Path, "id", opt.ID, "user", opt.User, "session", opt.Session, "before", opt.Before, "until", until, "limit", opt.Limit,
		"for_undo", opt.ForUndo, "for_stale", opt.ForStale, "for_writers", opt.ForWriters, "since", since)))
}

func (d *remote) Grep(ctx context.Context, opt api.GrepOptions) (api.GrepPage, error) {
	return post[api.GrepPage](ctx, d.c, d.path+"/grep", opt, true)
}

func (d *remote) Search(ctx context.Context, opt api.SearchOptions) (api.SearchPage, error) {
	return post[api.SearchPage](ctx, d.c, d.path+"/search", opt, true)
}

// silence is how long a watch may go without a byte. The server sends a
// heartbeat every 15 s.
var silence = 45 * time.Second

const maxEventLine = 4 << 10

func (d *remote) Watch(ctx context.Context, after int64) (<-chan int64, error) {
	stream, cancel := context.WithCancel(ctx)
	var body io.ReadCloser
	err := d.c.call(stream, get(d.path+"/events", values("after", after)), func(resp *http.Response) (bool, error) {
		if !hasType(resp, "text/event-stream") {
			return false, d.c.foreign(resp.StatusCode)
		}
		body = resp.Body
		return true, nil
	})
	if err != nil {
		cancel()
		return nil, err
	}
	out := make(chan int64, 1)
	go func() {
		defer close(out)
		defer cancel()
		defer body.Close()
		idle := time.AfterFunc(silence, cancel)
		defer idle.Stop()
		r := bufio.NewReaderSize(body, maxEventLine)
		long := false
		for {
			line, err := r.ReadSlice('\n')
			idle.Reset(silence)
			if errors.Is(err, bufio.ErrBufferFull) {
				long = true
				continue
			}
			if err != nil {
				return
			}
			if long {
				long = false
				continue
			}
			data, ok := strings.CutPrefix(string(line), "data:")
			var event struct {
				Seq int64 `json:"seq"`
			}
			if !ok || json.Unmarshal([]byte(data), &event) != nil || event.Seq <= after {
				continue
			}
			after = event.Seq
			// Only this goroutine sends, so there is room once the old value is out.
			select {
			case <-out:
			default:
			}
			out <- after
		}
	}()
	return out, nil
}
