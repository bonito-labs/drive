package store

import (
	"crypto/md5"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/remote"
)

// frontS3 speaks S3 for a remote.Memory, so that a server's own bucket and
// shared storage can be the same one.
type frontS3 struct {
	*remote.Memory
	address string
	key     atomic.Value // the only access key ID that it takes
	tags    atomic.Bool  // it tells the MD5 of what it got
	// before may refuse a request or change what is stored.
	before atomic.Pointer[func(method, name string, data []byte) ([]byte, error)]
}

func newFrontS3(t *testing.T, m *remote.Memory) *frontS3 {
	f := &frontS3{Memory: m}
	f.key.Store("key")
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	f.address = "s3://t?endpoint=" + srv.URL
	return f
}

func (f *frontS3) on(fn func(method, name string, data []byte) ([]byte, error)) {
	if fn == nil {
		f.before.Store(nil)
		return
	}
	f.before.Store(&fn)
}

func (f *frontS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/t"), "/")
	data, _ := io.ReadAll(r.Body)
	refuse := !strings.Contains(r.Header.Get("Authorization"), "Credential="+f.key.Load().(string)+"/")
	if fn := f.before.Load(); fn != nil && !refuse {
		var err error
		data, err = (*fn)(r.Method, name, data)
		refuse = err != nil
	}
	if refuse {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	ctx := r.Context()
	switch {
	case r.URL.Query().Has("list-type"):
		type object struct {
			Key  string
			Size int64
		}
		var page struct {
			XMLName  xml.Name `xml:"ListBucketResult"`
			Contents []object
		}
		f.List(ctx, r.URL.Query().Get("prefix"), "", func(o remote.Object) error {
			page.Contents = append(page.Contents, object{o.Name, o.Size})
			return nil
		})
		xml.NewEncoder(w).Encode(page)
	case r.Method == http.MethodPut:
		f.Put(ctx, name, data)
		if f.tags.Load() {
			w.Header().Set("ETag", fmt.Sprintf(`"%x"`, md5.Sum(data)))
		}
	case r.Method == http.MethodDelete:
		f.Delete(ctx, name)
		w.WriteHeader(http.StatusNoContent)
	default:
		body, err := f.Get(ctx, name, 0, -1)
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		defer body.Close()
		all, _ := io.ReadAll(body)
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(string(all)))
	}
}

func (f *frontS3) names(t testing.TB) (own, others []string) {
	t.Helper()
	check(t, f.List(bg, "", "", func(o remote.Object) error {
		if api.ValidHash(o.Name) || o.Name == markFile {
			own = append(own, o.Name)
		} else {
			others = append(others, o.Name)
		}
		return nil
	}))
	return own, others
}

var theKeys = BucketKeys{ID: "key", Secret: "very-secret"}

func alone(t testing.TB, dir string) *Store {
	t.Helper()
	s, err := Open(dir, Options{Getenv: noKeys, Log: quiet()})
	check(t, err)
	return s
}

// linkedData is a stopped folder whose large files are partly on the disk and
// partly in a bucket of its own.
type linkedData struct {
	dir, drive string
	token      string
	files      map[string][]byte // by id
}

func (l *linkedData) shows(t testing.TB, s *Store) {
	t.Helper()
	d, err := (&Account{s: s, token: l.token}).Open(bg, l.drive)
	check(t, err)
	for id, want := range l.files {
		reads(t, d, id, 0, want)
	}
}

func partlyMoved(t *testing.T, f *frontS3, moves int) *linkedData {
	t.Helper()
	l := &linkedData{dir: t.TempDir(), files: map[string][]byte{}}
	s, a, d := owned(t, l.dir, nil)
	info, err := d.Info(bg)
	check(t, err)
	l.drive, l.token = info.ID, a.token
	for i := range 6 {
		data := noise(100<<10 + i)
		l.files[save(t, d, fmt.Sprintf("%d.bin", i), 0, send(t, d, data)).ID] = data
	}
	check(t, s.Close())
	s = alone(t, l.dir)
	var mu sync.Mutex
	allowed := map[string]bool{}
	f.on(func(method, name string, data []byte) ([]byte, error) {
		if method == http.MethodPut && api.ValidHash(name) && len(data) > api.MaxInline {
			mu.Lock()
			defer mu.Unlock()
			if len(allowed) == moves && !allowed[name] {
				return nil, errors.New("not now")
			}
			allowed[name] = true
		}
		return data, nil
	})
	check(t, s.LinkBucket(bg, f.address, theKeys))
	for end := time.Now().Add(20 * time.Second); filesOnDisk(t, l.dir) != 6-moves; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("moved a wrong number of files")
		}
	}
	check(t, s.Close())
	f.on(nil)
	return l
}

func here(dir, name string) bool {
	_, err := os.Stat(filepath.Join(dir, name))
	return err == nil
}

func TestMovingChecksTheContentInTheBucket(t *testing.T) {
	t.Parallel()
	for _, tags := range []bool{false, true} {
		f := newFrontS3(t, remote.NewMemory())
		f.tags.Store(tags)
		l := partlyMoved(t, f, 0)
		s := alone(t, l.dir)
		// The bucket keeps something else of the same size, and says that all is well.
		check(t, s.Close())
		var spoiled atomic.Bool
		f.on(func(method, name string, data []byte) ([]byte, error) {
			if method == http.MethodPut && len(data) > api.MaxInline && !spoiled.Swap(true) {
				data = slices.Clone(data)
				data[7] ^= 1
			}
			return data, nil
		})
		s = alone(t, l.dir)
		untilMoved(t, s)
		l.shows(t, s)
		check(t, s.Close())
	}
}

func TestDamagedFilesWhileMoving(t *testing.T) {
	t.Parallel()
	f := newFrontS3(t, remote.NewMemory())
	l := partlyMoved(t, f, 0)
	var hashes []string
	disk := &Disk{dir: filepath.Join(l.dir, "blocks")}
	check(t, disk.listFiles(bg, func(hash string, _ int64) error { hashes = append(hashes, hash); return nil }))
	// One is cut off on the disk. Of another the bucket has a good copy, as after a crash.
	good, err := os.ReadFile(disk.file(hashes[1]))
	check(t, err)
	check(t, f.Put(bg, hashes[1], good))
	whole, err := os.ReadFile(disk.file(hashes[0]))
	check(t, err)
	for _, hash := range hashes[:2] {
		check(t, os.WriteFile(disk.file(hash), []byte("cut off"), 0o600))
	}
	s := alone(t, l.dir)
	defer s.Close()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		now, err := s.Storage(bg)
		check(t, err)
		if now.Blocks == 0 && now.Bytes == 0 && now.Damaged == 1 && filesOnDisk(t, l.dir) == 1 {
			break
		} else if time.Now().After(end) {
			t.Fatalf("%+v and %d on the disk", now, filesOnDisk(t, l.dir))
		}
	}
	// Whoever still has the file can bring it back.
	d, err := (&Account{s: s, token: l.token}).Open(bg, l.drive)
	check(t, err)
	check(t, d.PutBlock(bg, hashes[0], whole))
	l.shows(t, s)
}

func TestServerStartsWhenItsBucketDoesNotAnswer(t *testing.T) {
	t.Parallel()
	f := newFrontS3(t, remote.NewMemory())
	l := partlyMoved(t, f, 6)
	f.key.Store("replaced")
	if s, err := Attach(l.dir, Options{Getenv: noKeys}); err == nil || !strings.Contains(err.Error(), "used now. The service refused these keys") || !strings.Contains(err.Error(), "open Settings, then Storage") {
		s.Close()
		t.Fatal(err)
	}
	s := alone(t, l.dir)
	defer func() { s.Close() }()
	now, err := s.Storage(bg)
	if err != nil || !strings.HasPrefix(now.Problem, "The service refused these keys") {
		t.Fatalf("%+v %v", now, err)
	}
	check(t, s.LinkBucket(bg, f.address, BucketKeys{"replaced", "x"}))
	if now, err := s.Storage(bg); err != nil || now.Problem != "" {
		t.Fatalf("%+v %v", now, err)
	}
	l.shows(t, s)
	check(t, s.Close())

	// Somebody else took the bucket meanwhile. Nothing of theirs is touched.
	check(t, f.Put(bg, markFile, []byte("bkt_other\n")))
	theirs := api.HashBlock([]byte("theirs"))
	check(t, f.Put(bg, theirs, []byte("theirs")))
	f.key.Store("later")
	s = alone(t, l.dir)
	f.key.Store("replaced")
	s.Clean(bg)
	if ok, _ := f.Size(bg, theirs); ok == 0 {
		t.Error("the clean-up went through the bucket of another server")
	}
	if now, _ := s.Storage(bg); !strings.Contains(now.Problem, "does not have the files of this server") {
		t.Errorf("%+v", now)
	}
}

func TestShareDataWithAnOwnBucket(t *testing.T) {
	t.Parallel()
	for name, moves := range map[string]int{"none moved": 0, "some moved": 3, "all moved": 6} {
		t.Run(name, func(t *testing.T) {
			// Both are in one bucket, which is the hardest case.
			memory := remote.NewMemory()
			f := newFrontS3(t, memory)
			l := partlyMoved(t, f, moves)
			mine, _ := f.names(t)
			b := newBucket()
			b.objects = memory

			// With keys that do not work any more, nothing is shared.
			if moves > 0 {
				f.key.Store("replaced")
				if _, err := openEnd(l.dir, b.line(), nil); err == nil || !strings.Contains(err.Error(), "bucket of its own") {
					t.Fatal(err)
				}
				f.key.Store("key")
			}
			// Nor when a part cannot be read.
			if moves == 6 {
				f.on(func(method, name string, data []byte) ([]byte, error) {
					if method == http.MethodGet && name == mine[0] {
						return nil, errors.New("no")
					}
					return data, nil
				})
				if _, err := openEnd(l.dir, b.line(), nil); err == nil || !strings.Contains(err.Error(), "nothing is shared yet") {
					t.Fatal(err)
				}
				f.on(nil)
			}
			if b.len() != 0 || !here(l.dir, keysFile) {
				t.Fatal("something was shared, or the keys are gone")
			}
			s := alone(t, l.dir)
			l.shows(t, s)
			check(t, s.Close())
			mine, _ = f.names(t)

			for _, at := range []string{"blocks-sent", "committed", "appended", "applied"} {
				if _, err := openEnd(l.dir, b.line(), func(name string) error {
					if name == at {
						return errCrash
					}
					return nil
				}); err != nil && !errors.Is(err, errCrash) {
					t.Fatal(at, err)
				}
				if !here(l.dir, keysFile) {
					t.Fatal("the keys went before the data was shared:", at)
				}
				if b.len() > 0 {
					break
				}
			}
			s, err := openEnd(l.dir, b.line(), nil)
			check(t, err)
			defer func() { s.Close() }()
			if here(l.dir, keysFile) {
				t.Error("the keys of the earlier bucket are still here")
			}
			other, _ := joins(t, b)
			l.shows(t, s)
			l.shows(t, other)
			if here(other.dir, keysFile) || here(other.dir, claimFile) {
				t.Error("another computer got something of the earlier bucket")
			}
			for _, key := range []string{"bucket", "bucket_id"} {
				if v, err := other.Setting(bg, key); v != "" || err != nil {
					t.Error(key, v, err)
				}
			}
			if err := s.LinkBucket(bg, f.address, theKeys); api.CodeOf(err) != api.CodeExists || !strings.Contains(err.Error(), "shared storage") {
				t.Error(err)
			}
			if here(l.dir, keysFile) {
				t.Error("a refused bucket left its keys")
			}

			// Neither clean-up touches what the other made.
			if space, err := s.Space(bg); err != nil || (space.Earlier > 0) != (filesOnDisk(t, l.dir) > 0) {
				t.Errorf("%+v %v", space, err)
			}
			check(t, s.KeepAtMost(bg, 1e9))
			if n := filesOnDisk(t, l.dir); n != 0 {
				t.Errorf("%d old copies stay", n)
			}
			_, err = s.Clean(bg)
			check(t, err)
			if now, _ := f.names(t); !slices.Equal(now, mine) {
				t.Errorf("shared storage changed the objects of the earlier bucket: %d of %d", len(now), len(mine))
			}
			l.shows(t, s)

			// The folder leaves, and links the bucket again that it had.
			away := filepath.Join(t.TempDir(), "away")
			_, err = s.Backup(bg, away, false)
			check(t, err)
			if here(away, keysFile) || here(away, claimFile) {
				t.Error("a backup has something of the bucket")
			}
			check(t, KeepClaim(bg, l.dir, away))
			left := alone(t, away)
			defer func() { left.Close() }()
			check(t, left.LinkBucket(bg, f.address, theKeys))
			untilMoved(t, left)
			_, shared := f.names(t)
			_, err = left.Clean(bg)
			check(t, err)
			l.shows(t, left)
			if _, now := f.names(t); !slices.Equal(now, shared) {
				t.Error("the clean-up of the server alone changed the shared storage")
			}
			l.shows(t, other)
			if got, err := other.Verify(bg, true); err != nil || len(got.Problems) > 0 {
				t.Errorf("%+v %v", got, err)
			}
			stranger := alone(t, t.TempDir())
			defer stranger.Close()
			if err := stranger.LinkBucket(bg, f.address, theKeys); api.CodeOf(err) != api.CodeExists {
				t.Error("two servers took one bucket:", err)
			}
		})
	}
}

func TestKeysOfAnUnfinishedLinkGo(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	check(t, alone(t, dir).Close())
	check(t, saveKeys(dir, keptKeys{BucketKeys: theKeys}))
	check(t, alone(t, dir).Close())
	if here(dir, keysFile) {
		t.Error("the keys stay though no bucket is linked")
	}
}

func TestLinkedBucketKeepsItsRegion(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := newFrontS3(t, remote.NewMemory())
	in := func(region string) Options {
		return Options{Log: quiet(), Getenv: func(name string) string {
			if name == "AWS_REGION" {
				return region
			}
			return ""
		}}
	}
	s, err := Open(dir, in("eu-west-1"))
	check(t, err)
	check(t, s.LinkBucket(bg, f.address, theKeys))
	check(t, s.Close())
	s, err = Open(dir, in("us-west-2"))
	check(t, err)
	defer s.Close()
	if got := s.linked().region; got != "eu-west-1" {
		t.Error(got)
	}
}

// A follower gets the content of large files from wherever its leader has them,
// and nothing that leads to the bucket. It can link one of its own later.
func TestFollowAServerThatMovesToABucket(t *testing.T) {
	t.Parallel()
	l := lead(t)
	f := newFrontS3(t, remote.NewMemory())
	want := map[string][]byte{}
	for i := range 6 {
		data := noise(100<<10 + i)
		want[save(t, l.d, fmt.Sprintf("%d.bin", i), 0, send(t, l.d, data)).ID] = data
	}
	var puts atomic.Int64
	f.on(func(method, name string, data []byte) ([]byte, error) {
		if method == http.MethodPut && len(data) > api.MaxInline && puts.Add(1) > 3 {
			return nil, errors.New("not now")
		}
		return data, nil
	})
	check(t, l.s.LinkBucket(bg, f.address, theKeys))
	dir := t.TempDir()
	r := replica(t, dir, ReplicaOptions{})
	k := connect(t, l.s, r, nil, quick)
	l.caughtUp(k, r)
	k.stop()
	check(t, r.TakeOver(bg, Settings{}))
	if here(dir, keysFile) {
		t.Error("the follower has the keys of the bucket")
	}
	s := alone(t, dir)
	defer s.Close()
	if now, err := s.Storage(bg); err != nil || now.Bucket != "" {
		t.Errorf("%+v %v", now, err)
	}
	a, err := s.Account(l.secret, "")
	check(t, err)
	d, err := a.Open(bg, "Work")
	check(t, err)
	for id, data := range want {
		reads(t, d, id, 0, data)
	}
	if err := s.LinkBucket(bg, f.address, theKeys); api.CodeOf(err) != api.CodeExists {
		t.Error("it took the bucket of its leader:", err)
	}
	other := newFrontS3(t, remote.NewMemory())
	check(t, s.LinkBucket(bg, other.address, theKeys))
	untilMoved(t, s)
	for id, data := range want {
		reads(t, d, id, 0, data)
	}
}
