package store

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// lockedBucket is a bucket that takes one key and can be down.
type lockedBucket struct {
	address string
	key     atomic.Value
	down    atomic.Bool
}

func newLockedBucket(t *testing.T, key string) *lockedBucket {
	name, endpoint, _ := strings.Cut(fakeBucket(t).Bucket, "?endpoint=")
	to, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	b := &lockedBucket{}
	b.key.Store(key)
	proxy := httputil.NewSingleHostReverseProxy(to)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b.down.Load() || !strings.Contains(r.Header.Get("Authorization"), "Credential="+b.key.Load().(string)+"/") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	b.address = name + "?endpoint=" + srv.URL
	return b
}

func noKeys(string) string { return "" }

func filesOnDisk(t *testing.T, dir string) (n int) {
	t.Helper()
	d := &Disk{dir: filepath.Join(dir, "blocks")}
	if err := d.listFiles(bg, func(string, int64) error { n++; return nil }); err != nil {
		t.Fatal(err)
	}
	return n
}

func untilMoved(t *testing.T, s *Store) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if filesOnDisk(t, s.dir) == 0 {
			now, err := s.Storage(bg)
			if err != nil {
				t.Fatal(err)
			}
			if !now.Moving && now.Blocks == 0 && now.Bytes == 0 {
				return
			}
		}
		if time.Now().After(end) {
			t.Fatal("the files never left the disk")
		}
	}
}

func TestBucketReportsPendingScan(t *testing.T) {
	s, err := Open(t.TempDir(), Options{Getenv: noKeys})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Setup(bg, "Boss", "laptop"); err != nil {
		t.Fatal(err)
	}
	bucket := newLockedBucket(t, "first")
	// Hold the worker launch until we have read the status seen by a client
	// between publishing the bucket setting and counting the first block.
	done := make(chan error, 1)
	func() {
		s.copyMu.Lock()
		defer s.copyMu.Unlock()
		go func() { done <- s.LinkBucket(t.Context(), bucket.address, BucketKeys{"first", "x"}) }()
		timeout := time.After(10 * time.Second)
		for {
			select {
			case err := <-done:
				t.Fatalf("link ended before starting the scan: %v", err)
			case <-timeout:
				t.Fatal("bucket never became visible")
			case <-time.After(5 * time.Millisecond):
			}
			now, err := s.Storage(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if now.Bucket != "" {
				if !now.Moving || now.Blocks != 0 {
					t.Errorf("wrong status before counting files: %+v", now)
				}
				return
			}
		}
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	untilMoved(t, s)
}

func TestLinkABucketWhileServing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := Open(dir, Options{Getenv: noKeys})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	owner, err := s.Setup(bg, "Boss", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.signedIn(t, owner.Secret).CreateDrive(bg, "Work"); err != nil {
		t.Fatal(err)
	}
	d := openAs(t, s, owner.Secret, "Work")
	old := noise(5 << 20)
	before := save(t, d, "old.bin", 0, send(t, d, old))
	if filesOnDisk(t, dir) == 0 {
		t.Fatal("nothing to move")
	}

	b := newLockedBucket(t, "first")
	if err := s.LinkBucket(bg, b.address, BucketKeys{"wrong", "x"}); api.CodeOf(err) != api.CodeInvalid || !strings.Contains(err.Error(), "refused these keys") {
		t.Fatal("wrong keys:", err)
	}
	if err := s.LinkBucket(bg, "s3://t?endpoint=http://127.0.0.1:1", BucketKeys{"first", "x"}); err == nil || !strings.Contains(err.Error(), "cannot reach") {
		t.Error("nobody there:", err)
	}
	if now, err := s.Storage(bg); err != nil || now.Bucket != "" {
		t.Fatal(now, err)
	}
	if err := s.LinkBucket(bg, b.address, BucketKeys{"first", "x"}); err != nil {
		t.Fatal(err)
	}
	reads(t, d, before.ID, 0, old)
	fresh := noise(3 << 20)
	after := save(t, d, "new.bin", 0, send(t, d, fresh))
	untilMoved(t, s)
	reads(t, d, before.ID, 0, old)
	reads(t, d, after.ID, 0, fresh)
	if got, err := s.Verify(bg, true); err != nil || len(got.Problems) > 0 {
		t.Errorf("%+v %v", got, err)
	}
	if info, err := os.Stat(filepath.Join(dir, keysFile)); err != nil || os.PathSeparator == '/' && info.Mode().Perm() != 0o600 {
		t.Error("the keys can be read by others:", info, err)
	}

	// The owner replaces the keys.
	b.key.Store("second")
	if err := s.LinkBucket(bg, newLockedBucket(t, "second").address, BucketKeys{"second", "x"}); api.CodeOf(err) != api.CodeExists {
		t.Error("the files were left in the other bucket:", err)
	}
	if err := s.LinkBucket(bg, b.address, BucketKeys{"second", "x"}); err != nil {
		t.Fatal(err)
	}
	reads(t, d, before.ID, 0, old)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Nothing in the environment says where the files are.
	if s, err = Open(dir, Options{Getenv: noKeys}); err != nil {
		t.Fatal(err)
	}
	reads(t, openAs(t, s, owner.Secret, "Work"), before.ID, 0, old)

	other, err := Open(t.TempDir(), Options{Getenv: noKeys})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := other.LinkBucket(bg, b.address, BucketKeys{"second", "x"}); api.CodeOf(err) != api.CodeExists {
		t.Error("two servers took one bucket:", err)
	}
}

func TestMovingToABucketGoesOnAfterARestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := Open(dir, Options{Getenv: noKeys})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	owner, err := s.Setup(bg, "Boss", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.signedIn(t, owner.Secret).CreateDrive(bg, "Work"); err != nil {
		t.Fatal(err)
	}
	d := openAs(t, s, owner.Secret, "Work")
	data := noise(5 << 20)
	e := save(t, d, "big.bin", 0, send(t, d, data))
	b := newLockedBucket(t, "key")

	// Hold every block, so that none has moved when the server stops.
	for i := range s.stripes {
		s.stripes[i].Lock()
	}
	err = s.LinkBucket(bg, b.address, BucketKeys{"key", "x"})
	b.down.Store(true)
	for i := range s.stripes {
		s.stripes[i].Unlock()
	}
	if err != nil {
		t.Fatal(err)
	}
	reads(t, d, e.ID, 0, data)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if filesOnDisk(t, dir) == 0 {
		t.Fatal("the blocks left the disk without reaching the bucket")
	}
	b.down.Store(false)
	if s, err = Open(dir, Options{Getenv: noKeys}); err != nil {
		t.Fatal(err)
	}
	untilMoved(t, s)
	reads(t, openAs(t, s, owner.Secret, "Work"), e.ID, 0, data)
}
