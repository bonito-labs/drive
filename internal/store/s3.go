package store

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// Bucket keeps blocks in S3 or a service that speaks its protocol.
type Bucket struct {
	name   string // as it was given
	host   string // the bucket itself
	base   url.URL
	prefix string // of every key, "" or ending in a slash
	region string
	key    string
	secret string
	token  string
	http   *http.Client
	now    func() time.Time
	pause  time.Duration // before the first retry
}

const bucketTries = 4

// OpenBucket reads an address like s3://NAME/PREFIX?region=R&endpoint=URL. The
// keys come from the AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY that getenv finds.
func OpenBucket(address string, getenv func(string) string) (*Bucket, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "s3" || u.Host == "" || u.User != nil {
		return nil, errors.New("a bucket looks like s3://NAME or s3://NAME/FOLDER?endpoint=https://...")
	}
	q := u.Query()
	for name := range q {
		if name != "region" && name != "endpoint" {
			return nil, fmt.Errorf("a bucket address takes region and endpoint, not %q", name)
		}
	}
	b := &Bucket{
		name: address, host: u.Host, region: cmp.Or(q.Get("region"), getenv("AWS_REGION"), "us-east-1"),
		key: getenv("AWS_ACCESS_KEY_ID"), secret: getenv("AWS_SECRET_ACCESS_KEY"), token: getenv("AWS_SESSION_TOKEN"),
		now: time.Now, pause: 200 * time.Millisecond,
		http: &http.Client{
			Transport: &http.Transport{
				Proxy: http.ProxyFromEnvironment, MaxIdleConnsPerHost: 64, IdleConnTimeout: time.Minute,
				TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second, ForceAttemptHTTP2: true,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	if b.key == "" || b.secret == "" {
		return nil, errors.New("set AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY to the keys of the bucket")
	}
	if folder := strings.Trim(u.Path, "/"); folder != "" {
		b.prefix = folder + "/"
	}
	if endpoint := q.Get("endpoint"); endpoint != "" {
		e, err := url.Parse(endpoint)
		if err != nil || e.Scheme != "https" && e.Scheme != "http" || e.Host == "" || e.User != nil || e.RawQuery != "" || e.Fragment != "" {
			return nil, errors.New("the endpoint of a bucket looks like https://s3.example.com")
		}
		b.base = url.URL{Scheme: e.Scheme, Host: e.Host, Path: strings.TrimRight(e.Path, "/") + "/" + u.Host + "/"}
	} else {
		b.base = url.URL{Scheme: "https", Host: u.Host + ".s3." + b.region + ".amazonaws.com", Path: "/"}
	}
	return b, nil
}

func (b *Bucket) Put(ctx context.Context, hash string, data []byte) error {
	res, err := b.ask(ctx, http.MethodPut, hash, nil, data, "")
	if err != nil {
		return err
	}
	return finish(res)
}

func (b *Bucket) Has(ctx context.Context, hash string, size int64) (bool, error) {
	res, err := b.ask(ctx, http.MethodHead, hash, nil, nil, "")
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return res.ContentLength == size, finish(res)
}

func (b *Bucket) Get(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	if length <= 0 {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	body, err := b.from(ctx, hash, offset, length)
	if err != nil {
		return nil, err
	}
	return &download{ReadCloser: body, b: b, ctx: ctx, hash: hash, offset: offset, length: length, tries: bucketTries}, nil
}

// download asks for the rest when the connection breaks in the middle.
type download struct {
	io.ReadCloser
	b              *Bucket
	ctx            context.Context
	hash           string
	offset, length int64 // of what is still to come
	tries          int
}

func (d *download) Read(p []byte) (int, error) {
	for {
		n, err := d.ReadCloser.Read(p)
		d.offset, d.length = d.offset+int64(n), d.length-int64(n)
		if n > 0 && err != io.EOF {
			return n, nil
		} else if err == nil || err == io.EOF {
			return n, err
		} else if d.ctx.Err() != nil {
			return 0, d.ctx.Err()
		}
		if d.tries--; d.tries == 0 || d.length <= 0 {
			return 0, fmt.Errorf("%w: %w", errBucket, err)
		}
		rest, err := d.b.from(d.ctx, d.hash, d.offset, d.length)
		if err != nil {
			return 0, err
		}
		d.ReadCloser.Close()
		d.ReadCloser = rest
	}
}

func (b *Bucket) from(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	res, err := b.ask(ctx, http.MethodGet, hash, nil, nil, fmt.Sprintf("bytes=%d-%d", offset, offset+length-1))
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusPartialContent && offset > 0 {
		res.Body.Close()
		return nil, errors.New("the bucket ignores ranges")
	}
	return res.Body, nil
}

func (b *Bucket) Delete(ctx context.Context, hash string) error {
	res, err := b.ask(ctx, http.MethodDelete, hash, nil, nil, "")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return finish(res)
}

func (b *Bucket) List(ctx context.Context, fn func(hash string, size int64) error) error {
	query := url.Values{"list-type": {"2"}, "prefix": {b.prefix}}
	for {
		res, err := b.ask(ctx, http.MethodGet, "", query, nil, "")
		if err != nil {
			return err
		}
		var page struct {
			Contents []struct {
				Key  string
				Size int64
			}
			IsTruncated           bool
			NextContinuationToken string
		}
		err = xml.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&page)
		if err := errors.Join(err, finish(res)); err != nil {
			return fmt.Errorf("the bucket's list cannot be read: %w", err)
		}
		for _, o := range page.Contents {
			if hash := strings.TrimPrefix(o.Key, b.prefix); api.ValidHash(hash) {
				if err := errors.Join(fn(hash, o.Size), ctx.Err()); err != nil {
					return err
				}
			}
		}
		if !page.IsTruncated || page.NextContinuationToken == "" {
			return nil
		}
		query.Set("continuation-token", page.NextContinuationToken)
	}
}

const markFile = "bonito.txt"

// claimFile keeps the id of a bucket until the database does, so that taking it
// can be tried again after it was cut short.
const claimFile = "bucket.new"

// claimBucket takes an empty bucket, or an empty folder in one, for the server
// that has its data in dir.
func claimBucket(ctx context.Context, dir string, opt Options) (*Bucket, string, error) {
	b, err := OpenBucket(opt.Bucket, opt.getenv())
	if err != nil {
		return nil, "", err
	}
	claim := filepath.Join(dir, claimFile)
	kept, _ := os.ReadFile(claim)
	id := strings.TrimSpace(string(kept))
	mark, err := b.mark(ctx)
	if err == nil && mark == id && id != "" {
		return b, id, nil
	} else if err == nil {
		return nil, "", fmt.Errorf("%s belongs to another Bonito server. Give this one a folder of its own, such as s3://%s/second", b.name, b.host)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, "", err
	}
	id = newID("bkt")
	if err := errors.Join(os.WriteFile(claim, []byte(id), 0o600), syncFile(claim)); err != nil {
		return nil, "", err
	}
	return b, id, b.Put(ctx, markFile, []byte(id+"\n"))
}

// mark reads which server the bucket belongs to.
func (b *Bucket) mark(ctx context.Context) (string, error) {
	r, err := b.Get(ctx, markFile, 0, 100)
	if err != nil {
		return "", err
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	return strings.TrimSpace(string(data)), err
}

func (o Options) getenv() func(string) string {
	if o.Getenv != nil {
		return o.Getenv
	}
	return os.Getenv
}

// openBlobs finds where the large blocks of this data are, and settles it the
// first time that a bucket is given.
func (s *Store) openBlobs(q *conn, attached bool) (Blobs, error) {
	var kept, id string
	for key, into := range map[string]*string{"bucket": &kept, "bucket_id": &id} {
		if _, err := q.get(`SELECT value FROM meta WHERE key = ?`, []any{key}, into); err != nil {
			return nil, err
		}
	}
	address := cmp.Or(s.opt.Bucket, kept)
	if address == "" {
		disk, err := NewDisk(filepath.Join(s.dir, "blocks"))
		if err != nil {
			return nil, err
		}
		if !attached {
			disk.sweep()
		}
		disk.early = sameDevice(s.dir, disk.dir)
		return disk, nil
	}
	ctx, cancel := context.WithTimeout(bg, time.Minute)
	defer cancel()
	if kept == "" {
		var one int
		if used, err := q.get(`SELECT 1 FROM blocks WHERE size > ? LIMIT 1`, []any{api.MaxInline}, &one); err != nil {
			return nil, err
		} else if used {
			return nil, errors.New("this server has files on its disk already. To move them to a bucket, make a backup with bonito admin backup, then bonito admin restore with --bucket and a new --data folder")
		}
		b, id, err := claimBucket(ctx, s.dir, s.opt)
		if err != nil {
			return nil, err
		}
		if err := q.exec(`INSERT INTO meta (key, value) VALUES ('bucket', ?), ('bucket_id', ?)`, address, id); err != nil {
			return nil, err
		}
		return b, removeAll(filepath.Join(s.dir, claimFile))
	}
	b, err := OpenBucket(address, s.opt.getenv())
	if err != nil {
		return nil, err
	}
	mark, err := b.mark(ctx)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	} else if mark != id {
		return nil, fmt.Errorf("the files of this server are in %s, and %s is not that bucket", kept, address)
	}
	if address != kept {
		return b, q.exec(`UPDATE meta SET value = ? WHERE key = 'bucket'`, address)
	}
	return b, nil
}

func finish(res *http.Response) error {
	_, err := io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	return errors.Join(err, res.Body.Close())
}

// errBucket is trouble with a bucket that may pass.
var errBucket = errors.New("the bucket does not work")

// ask sends a request until the bucket answers it, and hands over a good answer.
func (b *Bucket) ask(ctx context.Context, method, key string, query url.Values, body []byte, span string) (*http.Response, error) {
	var last error
	for try := range bucketTries {
		if try > 0 {
			select {
			case <-time.After(b.pause << (try - 1)):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		u := b.base
		if key != "" {
			u.Path += b.prefix + key
		}
		u.RawPath = escapePath(u.Path)
		u.RawQuery = canonicalQuery(query)
		req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		if span != "" {
			req.Header.Set("Range", span)
		}
		b.sign(req, body)
		res, err := b.http.Do(req)
		if ctx.Err() != nil {
			if err == nil {
				res.Body.Close()
			}
			return nil, ctx.Err()
		} else if err != nil {
			last = err
			continue
		}
		if res.StatusCode/100 == 2 {
			return res, nil
		}
		said, _ := io.ReadAll(io.LimitReader(res.Body, 4<<10))
		res.Body.Close()
		var problem struct{ Code, Message string }
		xml.Unmarshal(said, &problem)
		last = fmt.Errorf("%s %s: %s %s", method, req.URL.Host, res.Status, strings.TrimSpace(problem.Code+" "+problem.Message))
		if res.StatusCode == http.StatusNotFound && problem.Code != "NoSuchBucket" {
			return nil, fmt.Errorf("%w (%v)", fs.ErrNotExist, last)
		}
		if res.StatusCode < 500 && res.StatusCode != http.StatusTooManyRequests && res.StatusCode != http.StatusRequestTimeout {
			break
		}
	}
	return nil, fmt.Errorf("%w: %w", errBucket, last)
}

// sign adds the headers of AWS Signature Version 4.
func (b *Bucket) sign(req *http.Request, body []byte) {
	now := b.now().UTC()
	day, stamp := now.Format("20060102"), now.Format("20060102T150405Z")
	req.Header.Set("X-Amz-Date", stamp)
	req.Header.Set("X-Amz-Content-Sha256", api.HashBlock(body))
	if b.token != "" {
		req.Header.Set("X-Amz-Security-Token", b.token)
	}
	names := []string{"host"}
	for name := range req.Header {
		names = append(names, strings.ToLower(name))
	}
	slices.Sort(names)
	var headers strings.Builder
	for _, name := range names {
		value := req.URL.Host
		if name != "host" {
			value = req.Header.Get(name)
		}
		headers.WriteString(name + ":" + strings.TrimSpace(value) + "\n")
	}
	signed := strings.Join(names, ";")
	canonical := strings.Join([]string{req.Method, req.URL.EscapedPath(), req.URL.RawQuery, headers.String(), signed, api.HashBlock(body)}, "\n")
	scope := day + "/" + b.region + "/s3/aws4_request"
	text := "AWS4-HMAC-SHA256\n" + stamp + "\n" + scope + "\n" + api.HashBlock([]byte(canonical))
	key := []byte("AWS4" + b.secret)
	for _, part := range []string{day, b.region, "s3", "aws4_request", text} {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(part))
		key = mac.Sum(nil)
	}
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+b.key+"/"+scope+", SignedHeaders="+signed+", Signature="+hex.EncodeToString(key))
}

// escape encodes all but the characters that a signature leaves as they are.
func escape(s string) string {
	var out strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			out.WriteByte(c)
		} else {
			out.WriteString("%" + strings.ToUpper(strconv.FormatInt(int64(c)+0x100, 16)[1:]))
		}
	}
	return out.String()
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i := range parts {
		parts[i] = escape(parts[i])
	}
	return strings.Join(parts, "/")
}

func canonicalQuery(q url.Values) string {
	var parts []string
	for name, values := range q {
		for _, v := range values {
			parts = append(parts, escape(name)+"="+escape(v))
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, "&")
}
