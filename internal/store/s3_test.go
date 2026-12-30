package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/bonito-labs/drive/internal/api"
)

// The first example of a signed GET in the documentation of S3.
func TestBucketSignature(t *testing.T) {
	b, err := OpenBucket("s3://examplebucket", func(name string) string {
		return map[string]string{"AWS_ACCESS_KEY_ID": "AKIAIOSFODNN7EXAMPLE", "AWS_SECRET_ACCESS_KEY": "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	b.now = func() time.Time { return time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC) }
	req := httptest.NewRequest("GET", "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	req.Header.Set("Range", "bytes=0-9")
	b.sign(req, nil)
	if got := req.Header.Get("Authorization"); !strings.HasSuffix(got, "Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41") {
		t.Fatal(got)
	}
}

func TestBucketAddress(t *testing.T) {
	keys := func(name string) string { return strings.TrimPrefix(name, "AWS_") }
	for _, bad := range []string{"", "bucket", "https://x", "s3://", "s3://k:s@b", "s3://b?endpoint=ftp://x", "s3://b?endpoint=https://k:s@x", "s3://b?endpoint=https://x%3Fy", "s3://b?endpoint=https://x%23y", "s3://b?secret=x"} {
		if _, err := OpenBucket(bad, keys); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	if _, err := OpenBucket("s3://b", func(string) string { return "" }); err == nil || !strings.Contains(err.Error(), "AWS_ACCESS_KEY_ID") {
		t.Error("no keys:", err)
	}
	b, err := OpenBucket("s3://b/a/c?region=eu-1", keys)
	if err != nil || b.base.String() != "https://b.s3.eu-1.amazonaws.com/" || b.prefix != "a/c/" {
		t.Error(b, err)
	}
	for endpoint, want := range map[string]string{
		"https://x":                "https://x/b/",
		"https://x/":               "https://x/b/",
		"https://x/storage/v1/s3":  "https://x/storage/v1/s3/b/",
		"https://x/storage/v1/s3/": "https://x/storage/v1/s3/b/",
	} {
		if b, err := OpenBucket("s3://b?endpoint="+endpoint, keys); err != nil || b.base.String() != want {
			t.Errorf("%s: %v %v, want %s", endpoint, b, err, want)
		}
	}
}

func TestBucketRetries(t *testing.T) {
	calls := 0
	answer := 503
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls < 3 || answer != 503 {
			w.WriteHeader(answer)
			fmt.Fprint(w, "<Error><Code>Why</Code></Error>")
			return
		}
		data, _ := io.ReadAll(r.Body)
		if string(data) != "data" {
			t.Errorf("the third try sent %q", data)
		}
	}))
	defer srv.Close()
	b, err := OpenBucket("s3://b?endpoint="+srv.URL, func(string) string { return "x" })
	if err != nil {
		t.Fatal(err)
	}
	b.pause = time.Millisecond
	if err := b.Put(t.Context(), "k", []byte("data")); err != nil || calls != 3 {
		t.Fatal(calls, err)
	}
	calls, answer = 0, 403
	if err := b.Put(t.Context(), "k", nil); !errors.Is(err, errBucket) || calls != 1 || !strings.Contains(err.Error(), "Why") {
		t.Fatal(calls, err)
	}
	answer = 404
	if _, err := b.Get(t.Context(), "k", 0, 1); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
}

// halfWriter breaks the connection halfway through a body.
type halfWriter struct {
	http.ResponseWriter
	left int64
}

func (w *halfWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *halfWriter) WriteHeader(code int) {
	fmt.Sscan(w.Header().Get("Content-Length"), &w.left)
	w.left /= 2
	w.ResponseWriter.WriteHeader(code)
}

func (w *halfWriter) Write(p []byte) (int, error) {
	if int64(len(p)) < w.left {
		w.left -= int64(len(p))
		return w.ResponseWriter.Write(p)
	}
	w.ResponseWriter.Write(p[:w.left])
	http.NewResponseController(w.ResponseWriter).Flush()
	panic(http.ErrAbortHandler)
}

// cutting is a bucket behind a network that breaks some downloads halfway.
func cutting(t testing.TB, opt Options, cut func(r *http.Request) bool) Options {
	name, endpoint, _ := strings.Cut(opt.Bucket, "?endpoint=")
	to, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(to)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.Header.Get("Range") != "bytes=0-99" && cut(r) {
			w = &halfWriter{ResponseWriter: w}
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	opt.Bucket = name + "?endpoint=" + srv.URL
	return opt
}

func TestBucketDownloadsThatBreakOff(t *testing.T) {
	t.Parallel()
	var always atomic.Bool
	s, err := Open(t.TempDir(), cutting(t, fakeBucket(t), func(r *http.Request) bool {
		return always.Load() || strings.HasPrefix(r.Header.Get("Range"), "bytes=0-")
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.blobs.(*Bucket).pause = time.Millisecond
	owner, err := s.Setup(bg, "Boss", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	a := s.signedIn(t, owner.Secret)
	if _, err := a.CreateDrive(bg, "Work"); err != nil {
		t.Fatal(err)
	}
	d := openAs(t, s, owner.Secret, "Work")
	big := noise(5 << 20)
	e := save(t, d, "big.bin", 0, send(t, d, big))

	reads(t, d, e.ID, 0, big)
	if got, err := s.Verify(bg, true); err != nil || len(got.Problems) > 0 {
		t.Errorf("%+v %v", got, err)
	}
	if done, err := s.Backup(bg, t.TempDir(), false); err != nil || done.Copied != 2 {
		t.Errorf("%+v %v", done, err)
	}

	// A block that cannot be read for now is not lost, so a copy has to wait for it.
	always.Store(true)
	r := replica(t, t.TempDir(), ReplicaOptions{})
	k := connect(t, s, r, nil, quick)
	if sent, _ := k.wait(); !errors.Is(sent, errBucket) || r.State().Missing != 0 {
		t.Fatal(sent, r.State().Missing)
	}
	always.Store(false)
	l := &leader{t: t, s: s, secret: owner.Secret}
	k = connect(t, s, r, nil, quick)
	l.caughtUp(k, r)
	k.stop()
	if err := r.TakeOver(bg, Settings{}); err != nil {
		t.Fatal(err)
	}
	next := open(t, r.dir)
	defer next.Close()
	reads(t, openAs(t, next, owner.Secret, "Work"), e.ID, 0, big)
}

// testBucket is a new folder of the bucket in BONITO_TEST_BUCKET.
func testBucket(t *testing.T) string {
	address := os.Getenv("BONITO_TEST_BUCKET")
	if address == "" {
		t.Skip("set BONITO_TEST_BUCKET, as in s3://test?endpoint=http://127.0.0.1:9000, and its keys")
	}
	name, query, _ := strings.Cut(address, "?")
	odd := "%20é+"
	if strings.Contains(query, "/storage/v1/s3") {
		odd = "%20+" // Supabase takes only ASCII names
	}
	return strings.TrimRight(name, "/") + "/" + newID("t") + odd + "?" + query
}

func TestBucket(t *testing.T) {
	b, err := OpenBucket(testBucket(t), os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	data := noise(200 << 10)
	hash := api.HashBlock(data)
	if there, err := b.Has(bg, hash, int64(len(data))); there || err != nil {
		t.Fatal(there, err)
	}
	if err := b.Delete(bg, hash); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := b.Put(bg, hash, data); err != nil {
			t.Fatal(err)
		}
	}
	if there, err := b.Has(bg, hash, int64(len(data))); !there || err != nil {
		t.Fatal(there, err)
	}
	for _, span := range [][2]int64{{0, int64(len(data))}, {0, api.BlockSize}, {1000, 5}, {int64(len(data)) - 1, 1}} {
		r, err := b.Get(bg, hash, span[0], span[1])
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		r.Close()
		if err != nil || !bytes.Equal(got, data[span[0]:min(span[0]+span[1], int64(len(data)))]) {
			t.Fatalf("%v: %d bytes, %v", span, len(got), err)
		}
	}
	want := map[string]bool{hash: true}
	for i := range 1100 {
		small := []byte(fmt.Sprint(i))
		want[api.HashBlock(small)] = true
	}
	var group errgroup.Group
	group.SetLimit(32)
	for i := range 1100 {
		group.Go(func() error {
			small := []byte(fmt.Sprint(i))
			return b.Put(bg, api.HashBlock(small), small)
		})
	}
	if err := group.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := b.List(bg, func(hash string, _ int64) error { delete(want, hash); return nil }); err != nil || len(want) > 0 {
		t.Fatal(len(want), "were not listed:", err)
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if err := b.Put(ctx, hash, data); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestServerOnABucket(t *testing.T) {
	opt := Options{Bucket: testBucket(t)}
	dir := t.TempDir()
	start := func(dir string, opt Options) *Store {
		t.Helper()
		s, err := Open(dir, opt)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	s := start(dir, opt)
	owner, err := s.Setup(bg, "Boss", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	a := s.signedIn(t, owner.Secret)
	made, err := a.CreateDrive(bg, "Work")
	if err != nil {
		t.Fatal(err)
	}
	d, err := a.Open(bg, made.ID)
	if err != nil {
		t.Fatal(err)
	}
	big := noise(5 << 20)
	e := save(t, d, "big.bin", 0, send(t, d, big))
	reads(t, d, e.ID, 0, big)
	if files, _ := os.ReadDir(dir + "/blocks"); len(files) > 0 {
		t.Fatal("blocks are on the disk too")
	}
	if done, err := s.Clean(bg); err != nil || done.Blocks != 0 {
		t.Fatalf("%+v %v", done, err)
	}
	if got, err := s.Verify(bg, true); err != nil || len(got.Problems) > 0 {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := Open(t.TempDir(), opt); err == nil || !strings.Contains(err.Error(), "another Bonito server") {
		t.Fatal("two servers took one bucket:", err)
	}
	backup := t.TempDir()
	if done, err := s.Backup(bg, backup, false); err != nil || done.Copied != done.Blocks || done.Copied == 0 {
		t.Fatalf("%+v %v", done, err)
	}
	s.Close()

	again := start(dir, Options{}) // it remembers where its files are
	a = again.signedIn(t, owner.Secret)
	if d, err = a.Open(bg, made.ID); err != nil {
		t.Fatal(err)
	}
	reads(t, d, e.ID, 0, big)
	again.Close()
	if _, err := Open(dir, Options{Bucket: testBucket(t)}); err == nil {
		t.Fatal("the server took a bucket without its files")
	}

	onDisk := start(backup, Options{})
	if _, ok := onDisk.blobs.(*Disk); !ok {
		t.Fatal("a backup still uses the bucket")
	}
	onDisk.Close()
	if _, err := Open(backup, Options{Bucket: testBucket(t)}); err == nil || !strings.Contains(err.Error(), "admin restore") {
		t.Fatal("files on the disk were left behind:", err)
	}
	moved, to := Options{Bucket: testBucket(t)}, t.TempDir()
	if _, err := Restore(bg, backup, to, RestoreOptions{Options: moved}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := claimBucket(bg, t.TempDir(), moved); err == nil {
		t.Fatal("another server took the bucket")
	}
	again2 := Options{Bucket: testBucket(t)}
	half := t.TempDir()
	if _, first, err := claimBucket(bg, half, again2); err != nil {
		t.Fatal(err)
	} else if _, second, err := claimBucket(bg, half, again2); err != nil || first != second {
		t.Fatal("a start that was cut short cannot be tried again:", err)
	}
	if _, err := Restore(bg, dir, t.TempDir(), RestoreOptions{}); err == nil || !strings.Contains(err.Error(), "admin backup") {
		t.Fatal("files in a bucket were left out of a restore")
	}
	last := start(to, Options{})
	if got, err := last.Verify(bg, true); err != nil || len(got.Problems) > 0 {
		t.Fatalf("%+v %v", got, err)
	}
	if d, err = last.signedIn(t, owner.Secret).Open(bg, made.ID); err != nil {
		t.Fatal(err)
	}
	reads(t, d, e.ID, 0, big)
}
