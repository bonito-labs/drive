package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/cloud"
	"github.com/bonito-labs/drive/internal/store"
)

const bucketSecret = "secret-of-the-bucket"

// ownBucket is enough of S3 for a server that keeps its large files there.
type ownBucket struct {
	address string

	mu    sync.Mutex
	key   string
	room  int // how many more large objects it takes; -1 for any number
	files map[string][]byte
}

func newOwnBucket(t *testing.T) *ownBucket {
	b := &ownBucket{key: "first", room: -1, files: map[string][]byte{}}
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	b.address = "s3://bonito?endpoint=" + srv.URL + "&region=here"
	return b
}

func (b *ownBucket) set(fn func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	fn()
}

func (b *ownBucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	data, there := b.files[r.URL.Path]
	switch {
	case !strings.Contains(r.Header.Get("Authorization"), "Credential="+b.key+"/"):
		w.WriteHeader(http.StatusForbidden)
	case r.URL.Query().Has("list-type"):
		io.WriteString(w, "<ListBucketResult></ListBucketResult>")
	case r.Method == http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		if len(body) > 1<<16 && b.room == 0 {
			w.WriteHeader(http.StatusForbidden)
			return
		} else if len(body) > 1<<16 && b.room > 0 {
			b.room--
		}
		b.files[r.URL.Path] = body
	case r.Method == http.MethodDelete:
		delete(b.files, r.URL.Path)
	case !there:
		w.WriteHeader(http.StatusNotFound)
	default:
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}
}

func (c computer) storage(t *testing.T, method, body string) (int, string) {
	t.Helper()
	s := c.saved(t)
	req, err := http.NewRequest(method, s.URL+"/v1/storage", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+s.Token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	said, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(said)
}

func (c computer) link(t *testing.T, b *ownBucket) (int, string) {
	t.Helper()
	return c.storage(t, "POST", fmt.Sprintf(`{"bucket":%q,"keys":{"id":%q,"secret":%q}}`, b.address, b.key, bucketSecret))
}

// noSecretIn looks for the keys of the bucket in every file of a computer.
func noSecretIn(t *testing.T, dir string, but ...string) {
	t.Helper()
	if err := filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || filepath.Ext(name) == ".lock" || d.Name() == "lock" || strings.HasSuffix(name, "-shm") {
			return nil
		}
		for _, b := range but {
			if name == b {
				return nil
			}
		}
		if data, err := os.ReadFile(name); err == nil && bytes.Contains(data, []byte(bucketSecret)) {
			t.Errorf("the key of the bucket is in %s", name)
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
}

func large(i int) string { return fmt.Sprintf("file %d\n", i) + bigText }

func untilOnDisk(t *testing.T, c computer, want int) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		found, _ := filepath.Glob(filepath.Join(c.dir(), "blocks", "??", "*"))
		if len(found) == want {
			return
		} else if time.Now().After(end) {
			t.Fatalf("%d large files on the disk, want %d", len(found), want)
		}
	}
}

func TestCloudWithAnOwnBucket(t *testing.T) {
	f, bucket := newCloud(t), newOwnBucket(t)
	a := newComputer(t)
	a.up(t)
	for i := range 4 {
		a.put(t, fmt.Sprintf("Drive:%d.txt", i), large(i))
	}
	bucket.set(func() { bucket.room = 2 })
	if status, said := a.link(t, bucket); status != 200 || strings.Contains(said, bucketSecret) {
		t.Fatal(status, said)
	}
	untilOnDisk(t, a, 2)
	keys := filepath.Join(a.dir(), bucketKeys)
	noSecretIn(t, a["HOME"], keys)

	// The keys are replaced at the service and not here.
	bucket.set(func() { bucket.key = "second" })
	r := f.connect(a, project)
	if r.status == 0 || !strings.Contains(r.errOut, "Settings, then Storage") || a.place(t) != nil || !a.status(t).Running {
		t.Fatalf("%+v", r)
	}
	if n := f.project(project); n != nil {
		if _, err := n.Size(t.Context(), "log/0000000000000000001"); err == nil {
			t.Fatal("something was shared")
		}
	}
	a.ok(t, "down")
	a.up(t) // which has to work, as only the server takes new keys
	if status, said := a.link(t, bucket); status != 200 || strings.Contains(said, "problem") {
		t.Fatal(status, said)
	}

	// Two files are here and two in the bucket, and moving goes on.
	done := mustConnect(t, f, a, project)
	if !strings.Contains(done.out, "does not use your earlier bucket any more") || !strings.Contains(done.out, "s3://bonito") {
		t.Errorf("connecting does not speak of the bucket: %s", done.out)
	}
	if _, err := os.Stat(keys); err == nil {
		t.Error("the keys of the bucket are still here")
	}
	noSecretIn(t, a["HOME"])
	b := newComputer(t)
	mustConnect(t, f, b, project)
	bucket.set(func() { bucket.key = "nobody" }) // nothing may need it now
	for i := range 4 {
		for name, c := range map[string]computer{"first": a, "second": b} {
			if got := c.ok(t, "cat", fmt.Sprintf("Drive:%d.txt", i)).out; got != large(i) {
				t.Errorf("file %d on the %s computer: %d bytes", i, name, len(got))
			}
		}
	}
	a.ok(t, "cloud", "space", "--keep", "1")
	backup := filepath.Join(t.TempDir(), "backup")
	a.ok(t, "admin", "backup", backup)
	noSecretIn(t, backup)

	bucket.set(func() { bucket.key, bucket.room = "first", -1 })
	if status, said := a.link(t, bucket); status == 200 || !strings.Contains(said, "shared storage") {
		t.Error(status, said)
	}
	var now struct {
		Bucket string
		Shared *struct {
			Name  string
			Space store.Space
		}
	}
	if status, said := a.storage(t, "GET", ""); status != 200 || json.Unmarshal([]byte(said), &now) != nil || now.Bucket != "" || now.Shared == nil || now.Shared.Name != cloud.Name(project) || now.Shared.Space.Most != 1e9 {
		t.Error(status, said)
	}

	// On its own again, it may take the bucket that it had.
	a.ok(t, "cloud", "disconnect")
	if status, said := a.link(t, bucket); status != 200 {
		t.Fatal(status, said)
	}
	untilOnDisk(t, a, 0)
	for i := range 4 {
		if got := a.ok(t, "cat", fmt.Sprintf("Drive:%d.txt", i)).out; got != large(i) {
			t.Errorf("file %d after leaving: %d bytes", i, len(got))
		}
	}
	noSecretIn(t, a["HOME"], keys)
}

func TestCloudSetsADriveWithABucketAside(t *testing.T) {
	f, bucket := newCloud(t), newOwnBucket(t)
	a, b := newComputer(t), newComputer(t)
	a.up(t)
	a.put(t, "Drive:note.txt", "from a\n")
	mustConnect(t, f, a, project)
	b.up(t)
	b.put(t, "Drive:big.txt", bigText)
	if status, said := b.link(t, bucket); status != 200 {
		t.Fatal(status, said)
	}
	untilOnDisk(t, b, 0)
	token := b.saved(t).Token
	r := mustConnect(t, f, b, project, "--set-aside")
	found := regexp.MustCompile(`put aside in (.*)\n`).FindStringSubmatch(r.out)
	if found == nil || !strings.Contains(r.out, "Keep what is in it") {
		t.Fatalf("%+v", r)
	}
	if _, err := os.Stat(filepath.Join(b.dir(), bucketKeys)); err == nil {
		t.Error("the shared folder has the keys of the bucket")
	}
	if r := b.run("put", filepath.Join(found[1], bucketKeys), "Drive:x"); r.status == 0 {
		t.Error("the keys of the folder that was put aside can be sent")
	}
	s, err := store.Open(found[1], store.Options{Log: quietLog})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	account, err := s.Account(token, "")
	if err != nil {
		t.Fatal(err)
	}
	d, err := account.Open(t.Context(), "Drive")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Verify(t.Context(), true); err != nil || len(got.Problems) > 0 {
		t.Errorf("%+v %v", got, err)
	}
	if e, err := d.Stat(t.Context(), "big.txt"); err != nil || e.Size != int64(len(bigText)) {
		t.Errorf("%+v %v", e, err)
	}
}

func TestSameBucket(t *testing.T) {
	for _, tt := range []struct {
		own, shared string
		same        bool
	}{
		{"s3://bonito?endpoint=https://abcdefgh.storage.supabase.co/storage/v1/s3&region=x", project, true},
		{"s3://bonito/files?endpoint=https://abcdefgh.supabase.co/storage/v1/s3", project, true},
		{"s3://files?endpoint=https://abcdefgh.storage.supabase.co/storage/v1/s3", project, false},
		{"s3://bonito?endpoint=https://other.storage.supabase.co/storage/v1/s3", project, false},
		{"s3://bonito", project, false},
		{"s3://x/one?region=a", "s3://x/two?region=a", true},
		{"s3://x?endpoint=https://s3.a.amazonaws.com", "s3://x?region=a", true},
		{"s3://x?endpoint=https://one.example", "s3://x?endpoint=https://two.example", false},
		{"s3://x", "s3://y", false},
	} {
		if got := sameBucket(tt.own, cloud.Settings{Address: tt.shared}); got != tt.same {
			t.Errorf("%s and %s: %v", tt.own, tt.shared, got)
		}
	}
}

func TestKeysOfABucketStayHere(t *testing.T) {
	a := newComputer(t)
	a.up(t)
	work := filepath.Join(a["HOME"], "work")
	for name, text := range map[string]string{
		"note.txt": "hello\n", "bucket.json": `{"id":"key","secret":"x","region":"y"}`, "app/bucket.json": `{"id":"key","name":"photos"}`,
	} {
		name = filepath.Join(work, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	a.ok(t, "import", work, "Drive:work")
	if got := strings.Fields(a.ok(t, "find", "**").out); len(got) != 2 || got[0] != "work/app/bucket.json" || got[1] != "work/note.txt" {
		t.Errorf("%q", got)
	}
	if r := a.run("put", filepath.Join(work, "bucket.json"), "Drive:x"); r.status == 0 || !strings.Contains(r.errOut, "Nothing was uploaded") {
		t.Errorf("%+v", r)
	}
}
