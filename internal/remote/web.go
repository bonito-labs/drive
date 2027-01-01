package remote

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	tries    = 4
	longWait = 30 * time.Second // the longest that a storage may ask to wait
	silences = 2                // tries without any answer, as each takes long
	// The system takes up to unsent bytes of an upload before they are on the way,
	// so they can take a while after the last sign of progress. slowest is how
	// many a second then have to go.
	unsent  = 512 << 10
	slowest = 32 << 10
)

var errStalled = errors.New("the connection stalled")

// web talks to a storage over HTTP.
type web struct {
	http   *http.Client
	base   url.URL // the path ends in a slash
	pause  time.Duration
	stall  time.Duration // how long nothing may happen
	secret string
	auth   func(*http.Request, []byte)
	read   func(*http.Response, []byte) *refusal
}

func newWeb(secret string) web {
	return web{
		pause: 200 * time.Millisecond, stall: 15 * time.Second, secret: secret,
		http: &http.Client{
			Transport: &http.Transport{
				Proxy: http.ProxyFromEnvironment, DialContext: dial, MaxIdleConnsPerHost: 64, IdleConnTimeout: time.Minute,
				TLSHandshakeTimeout: 10 * time.Second, ForceAttemptHTTP2: true, DisableCompression: true,
				// A laptop that wakes up would otherwise go on using dead connections.
				HTTP2: &http.HTTP2Config{SendPingTimeout: 15 * time.Second, PingTimeout: 15 * time.Second},
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func dial(ctx context.Context, network, address string) (net.Conn, error) {
	c, err := new(net.Dialer).DialContext(ctx, network, address)
	if tcp, ok := c.(*net.TCPConn); ok && err == nil {
		tcp.SetWriteBuffer(unsent)
	}
	return c, err
}

type request struct {
	method string
	path   string // below the base
	query  url.Values
	header map[string]string
	body   []byte
	probe  bool // an internal error is an answer too
}

// refusal is an answer other than success.
type refusal struct {
	status  int
	code    string
	text    string
	missing bool // there is no such object
	taken   bool // the name is
	again   bool // another try may help
	down    bool // it may work later, but not soon
	wait    time.Duration

	kind error // ErrRefused, ErrFull, ErrPaused or nil
}

func (r *refusal) Unwrap() error { return r.kind }

func (r *refusal) Error() string { return r.text }

func refused(err error) *refusal {
	var r *refusal
	if errors.As(err, &r) {
		return r
	}
	return &refusal{}
}

func unavailable(err error) error {
	if errors.Is(err, ErrUnavailable) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrUnavailable, err)
}

// try sends a request until it is answered and take, which owns the body, is
// content with the answer.
func (w *web) try(ctx context.Context, r request, take func(*http.Response) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var last error
	silent := 0
	for try := range tries {
		if try > 0 {
			if err := w.sleep(ctx, try, refused(last).wait); err != nil {
				return unavailable(err)
			}
		}
		res, err := w.once(ctx, r)
		if err == nil {
			err = take(res)
		}
		if err == nil {
			return nil
		} else if ctx.Err() != nil {
			return unavailable(ctx.Err())
		}
		last = err
		if errors.Is(err, errStalled) {
			if silent++; silent == silences {
				break
			}
		}
		no := refused(err)
		if r.probe && no.status == http.StatusInternalServerError {
			return err
		} else if no.status == 0 || no.again && no.wait <= longWait {
			continue
		}
		// An earlier try may have changed something although this one did not.
		if no.again || no.down || try > 0 && r.method != http.MethodGet && r.method != http.MethodHead {
			break
		}
		return err
	}
	return unavailable(last)
}

func (w *web) sleep(ctx context.Context, try int, atLeast time.Duration) error {
	pause := w.pause << (try - 1)
	pause += rand.N(pause/2 + 1)
	select {
	case <-time.After(max(pause, atLeast)):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ask reads the whole answer into what take gets.
func (w *web) ask(ctx context.Context, r request, take func(http.Header, []byte) error) error {
	return w.try(ctx, r, func(res *http.Response) error {
		defer res.Body.Close()
		if take == nil {
			io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20)) // it is done, whatever happens to the rest
			return nil
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
		if err != nil {
			return err
		}
		return take(res.Header, data)
	})
}

func (w *web) once(ctx context.Context, r request) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	left := &patience{limit: w.stall, timer: time.AfterFunc(w.stall, func() { cancel(errStalled) })}
	res, err := w.send(ctx, r, left)
	left.end()
	if err != nil {
		if context.Cause(ctx) == errStalled {
			err = errStalled
		}
		cancel(nil)
		return nil, err
	}
	res.Body = &stream{res.Body, ctx, cancel, w.stall}
	return res, nil
}

// patience ends a request when nothing happens for too long.
type patience struct {
	mu    sync.Mutex
	timer *time.Timer // nil after the end
	limit time.Duration
}

func (p *patience) more(taken int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.timer != nil {
		p.timer.Reset(p.limit + time.Duration(min(taken, unsent))*time.Second/slowest)
	}
}

func (p *patience) end() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.timer.Stop()
	p.timer = nil
}

// upload is the body of a request. Whenever more of it is taken, there is more time.
type upload struct {
	data  *bytes.Reader
	taken int
	*patience
}

func (u *upload) Read(p []byte) (int, error) {
	n, err := u.data.Read(p)
	if u.taken += n; n > 0 {
		u.more(u.taken)
	}
	return n, err
}

func (u *upload) Close() error { return nil }

func (w *web) send(ctx context.Context, r request, left *patience) (*http.Response, error) {
	u := w.base
	u.Path += r.path
	u.RawPath = escapePath(u.Path)
	u.RawQuery = canonicalQuery(r.query)
	req, err := http.NewRequestWithContext(ctx, r.method, u.String(), nil)
	if err != nil {
		return nil, errors.New("the address of the storage cannot be used")
	}
	if len(r.body) > 0 {
		// The client begins again on a connection that turns out to be closed.
		req.GetBody = func() (io.ReadCloser, error) {
			return &upload{data: bytes.NewReader(r.body), patience: left}, nil
		}
		req.Body, _ = req.GetBody()
		req.ContentLength = int64(len(r.body))
	}
	for name, value := range r.header {
		req.Header.Set(name, value)
	}
	if w.auth != nil {
		w.auth(req, r.body)
	}
	res, err := w.http.Do(req)
	if err != nil {
		if e, ok := errors.AsType[*url.Error](err); ok {
			err = e.Err
		}
		if e, ok := errors.AsType[*net.DNSError](err); ok && e.IsNotFound {
			return nil, fmt.Errorf("%s is not found. Check the address and the internet connection. A Supabase project that is paused or deleted is not found either", u.Hostname())
		}
		return nil, fmt.Errorf("%s: %w", u.Host, err)
	}
	if res.StatusCode/100 == 2 {
		return res, nil
	}
	defer res.Body.Close()
	said, _ := io.ReadAll(io.LimitReader(res.Body, 16<<10))
	no := w.read(res, said)
	no.text = strings.ReplaceAll(no.text, w.secret, "[key]")
	after := res.Header.Get("Retry-After")
	if seconds, err := strconv.Atoi(after); err == nil {
		no.wait = time.Duration(min(max(seconds, 0), 1e6)) * time.Second
	} else if at, err := http.ParseTime(after); err == nil {
		no.wait = time.Until(at)
	}
	return nil, no
}

// stream gives up when nothing comes for too long.
type stream struct {
	io.ReadCloser
	ctx    context.Context
	cancel context.CancelCauseFunc
	limit  time.Duration
}

func (s *stream) Read(p []byte) (int, error) {
	timer := time.AfterFunc(s.limit, func() { s.cancel(errStalled) })
	defer timer.Stop()
	n, err := s.ReadCloser.Read(p)
	if err != nil && err != io.EOF && context.Cause(s.ctx) == errStalled {
		err = errStalled
	}
	return n, err
}

func (s *stream) Close() error {
	s.cancel(nil)
	return s.ReadCloser.Close()
}

// get reads a part of an object. The length must not be 0.
func (w *web) get(ctx context.Context, r request, offset, length int64) (io.ReadCloser, error) {
	d := &download{w: w, ctx: ctx, r: r, offset: offset, left: length, tries: tries}
	if err := d.open(true); err != nil {
		return nil, err
	}
	return d, nil
}

// download asks for the rest when the connection breaks in the middle.
type download struct {
	w            *web
	ctx          context.Context
	r            request
	body         io.ReadCloser
	tag          string
	offset, left int64 // of what is still to come, which is negative while it is unknown
	got          int64 // since the last request
	tries        int
}

func (d *download) open(first bool) error {
	r := d.r
	if d.offset > 0 || d.left > 0 {
		end := ""
		if d.left > 0 && d.offset <= math.MaxInt64-(d.left-1) {
			end = strconv.FormatInt(d.offset+(d.left-1), 10)
		}
		r.header = map[string]string{"Range": fmt.Sprintf("bytes=%d-%s", d.offset, end)}
	}
	return d.w.try(d.ctx, r, func(res *http.Response) error {
		tag := strings.TrimPrefix(res.Header.Get("ETag"), "W/")
		if res.StatusCode != http.StatusPartialContent && d.offset > 0 {
			res.Body.Close()
			return &refusal{status: res.StatusCode, text: "the storage ignores ranges, so Bonito cannot use it"}
		} else if !first && tag != d.tag {
			res.Body.Close()
			return &refusal{status: res.StatusCode, text: "the object changed while it was read", down: true}
		}
		if size := res.ContentLength; size >= 0 && (d.left < 0 || first && size < d.left) {
			d.left = size
		}
		d.body, d.tag, d.got, d.r.probe = res.Body, tag, 0, false
		return nil
	})
}

func (d *download) Read(p []byte) (int, error) {
	if d.left == 0 {
		return 0, io.EOF
	} else if d.left > 0 {
		p = p[:min(int64(len(p)), d.left)]
	}
	for {
		n, err := d.body.Read(p)
		d.offset, d.got = d.offset+int64(n), d.got+int64(n)
		if d.left > 0 {
			d.left -= int64(n)
			if err == io.EOF && d.left > 0 {
				err = io.ErrUnexpectedEOF
			}
		}
		if n > 0 && err != nil && err != io.EOF {
			return n, nil // the next call meets the same error
		} else if err == nil || err == io.EOF {
			return n, err
		} else if d.ctx.Err() != nil {
			return 0, unavailable(d.ctx.Err())
		}
		if d.got >= 1<<20 {
			d.tries = tries
		}
		if d.tries--; d.tries == 0 {
			return 0, unavailable(err)
		}
		d.body.Close()
		if err := d.open(false); err != nil {
			d.body = failed{err}
			return 0, err
		}
	}
}

func (d *download) Close() error { return d.body.Close() }

type failed struct{ err error }

func (f failed) Read([]byte) (int, error) { return 0, f.err }
func (f failed) Close() error             { return nil }

// md5In returns the hash that an ETag is when an object came in one piece.
func md5In(tag string) string {
	tag = strings.ToLower(strings.Trim(tag, `"`))
	if sum, err := hex.DecodeString(tag); err != nil || len(sum) != 16 {
		return ""
	}
	return tag
}

func nothing() io.ReadCloser { return io.NopCloser(bytes.NewReader(nil)) }

func missing(name string) error { return fmt.Errorf("%s: %w", name, fs.ErrNotExist) }

// checkName finds names that a server or proxy on the way might read as another.
func checkName(name string) error {
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("%q cannot be the name of an object", name)
		}
	}
	if strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || r > '~' }) {
		return fmt.Errorf("%q cannot be the name of an object, which takes plain English letters only", name)
	}
	return nil
}

// folderPrefix is what the names of a folder begin with.
func folderPrefix(folder string) (string, error) {
	folder = strings.Trim(folder, "/")
	if folder == "" {
		return "", nil
	}
	return folder + "/", checkName(folder)
}

func said(res *http.Response, parts ...string) string {
	parts = slices.DeleteFunc(parts, func(s string) bool { return s == "" })
	return cmp.Or(strings.Join(slices.Compact(parts), ", "), res.Status)
}
