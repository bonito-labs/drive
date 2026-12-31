package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/cloud"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/privatefile"
	"github.com/bonito-labs/drive/internal/remote"
	"github.com/bonito-labs/drive/internal/server"
	"github.com/bonito-labs/drive/internal/store"
)

// These tests use a bucket of their own. It is a
// remote.Memory behind HTTP, since bonito up runs the server as another process.

const testCloud = "BONITO_TEST_CLOUD"

func init() {
	cloud.OpenObjects = func(ctx context.Context, s cloud.Settings) (remote.Objects, error) {
		return httpObjects{os.Getenv(testCloud) + "/" + url.PathEscape(s.Address), s.Key}, nil
	}
	cloud.CheckObjects = func(ctx context.Context, o remote.Objects) error {
		return o.List(ctx, "", "~", func(remote.Object) error { return nil })
	}
}

type bucketCall struct {
	Do, Name, After string
	Data            []byte
	Offset, Length  int64
}

type bucketReply struct {
	Error string
	Data  []byte
	Size  int64
	Found []remote.Object
}

// cloudFake is a service with several projects, all with one key.
type cloudFake struct {
	mu       sync.Mutex
	key      string
	projects map[string]*remote.Memory
	before   func(call, name string) error
	http     *httptest.Server
}

func newCloud(t *testing.T) *cloudFake {
	f := &cloudFake{key: "sb_secret_" + rand.Text(), projects: map[string]*remote.Memory{}}
	f.http = httptest.NewServer(f)
	t.Cleanup(f.http.Close)
	t.Setenv(testCloud, f.http.URL)
	return f
}

func (f *cloudFake) fail(before func(call, name string) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.before = before
}

func (f *cloudFake) project(address string) *remote.Memory {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.projects[address] == nil {
		m := remote.NewMemory()
		m.Before = func(_ context.Context, call, name string) error {
			f.mu.Lock()
			before := f.before
			f.mu.Unlock()
			if before == nil {
				return nil
			}
			return before(call, name)
		}
		f.projects[address] = m
	}
	return f.projects[address]
}

func (f *cloudFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	key := f.key
	f.mu.Unlock()
	if r.Header.Get("Authorization") != key {
		http.Error(w, "no", http.StatusUnauthorized)
		return
	}
	address, _ := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/"))
	m, ctx := f.project(address), r.Context()
	var c bucketCall
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var out bucketReply
	var err error
	switch c.Do {
	case "create":
		err = m.Create(ctx, c.Name, c.Data)
	case "put":
		err = m.Put(ctx, c.Name, c.Data)
	case "get":
		var body io.ReadCloser
		if body, err = m.Get(ctx, c.Name, c.Offset, c.Length); err == nil {
			out.Data, err = io.ReadAll(body)
		}
	case "size":
		out.Size, err = m.Size(ctx, c.Name)
	case "delete":
		err = m.Delete(ctx, c.Name)
	case "list":
		err = m.List(ctx, c.Name, c.After, func(o remote.Object) error { out.Found = append(out.Found, o); return nil })
	}
	switch {
	case errors.Is(err, remote.ErrExists):
		out.Error = "exists"
	case errors.Is(err, fs.ErrNotExist):
		out.Error = "missing"
	case err != nil:
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	json.NewEncoder(w).Encode(out)
}

type httpObjects struct{ url, key string }

func (o httpObjects) ask(ctx context.Context, c bucketCall) (out bucketReply, err error) {
	body, _ := json.Marshal(c)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.url, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	req.Header.Set("Authorization", o.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return out, fmt.Errorf("%w: %w", remote.ErrUnavailable, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return out, fmt.Errorf("the key %s was refused: %w", o.key, cloud.ErrRefused) // as a careless library would
	default:
		return out, fmt.Errorf("%w: status %d", remote.ErrUnavailable, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return out, fmt.Errorf("%w: %w", remote.ErrUnavailable, err)
	}
	switch out.Error {
	case "exists":
		return out, remote.ErrExists
	case "missing":
		return out, fs.ErrNotExist
	}
	return out, nil
}

func (o httpObjects) Create(ctx context.Context, name string, data []byte) error {
	_, err := o.ask(ctx, bucketCall{Do: "create", Name: name, Data: data})
	return err
}

func (o httpObjects) Put(ctx context.Context, name string, data []byte) error {
	_, err := o.ask(ctx, bucketCall{Do: "put", Name: name, Data: data})
	return err
}

func (o httpObjects) Get(ctx context.Context, name string, offset, length int64) (io.ReadCloser, error) {
	out, err := o.ask(ctx, bucketCall{Do: "get", Name: name, Offset: offset, Length: length})
	return io.NopCloser(bytes.NewReader(out.Data)), err
}

func (o httpObjects) Size(ctx context.Context, name string) (int64, error) {
	out, err := o.ask(ctx, bucketCall{Do: "size", Name: name})
	return out.Size, err
}

func (o httpObjects) Delete(ctx context.Context, name string) error {
	_, err := o.ask(ctx, bucketCall{Do: "delete", Name: name})
	return err
}

func (o httpObjects) List(ctx context.Context, prefix, after string, fn func(remote.Object) error) error {
	out, err := o.ask(ctx, bucketCall{Do: "list", Name: prefix, After: after})
	for _, found := range out.Found {
		if err := fn(found); err != nil {
			return err
		}
	}
	return err
}

func getAll(ctx context.Context, o remote.Objects, name string) ([]byte, error) {
	r, err := o.Get(ctx, name, 0, -1)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

const project = "https://abcdefgh.supabase.co"

func (f *cloudFake) connect(c computer, args ...string) result {
	return bonito(c, f.key+"\n", append([]string{"cloud", "connect", "--key-stdin"}, args...)...)
}

func mustConnect(t *testing.T, f *cloudFake, c computer, args ...string) result {
	t.Helper()
	r := f.connect(c, args...)
	if r.status != 0 {
		t.Fatalf("connect: %+v", r)
	}
	return r
}

func (c computer) put(t *testing.T, path, text string) {
	t.Helper()
	if r := bonito(c, text, "put", "--replace", "-", path); r.status != 0 {
		t.Fatalf("put %s: %+v", path, r)
	}
}

func (c computer) dir() string { return filepath.Join(c["BONITO_HOME"], "server") }

func (c computer) place(t *testing.T) *cloud.Place {
	t.Helper()
	p, err := cloud.Of(c.dir())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// noKeyIn looks for the key in everything that was printed and in every file
// but the one that is for it.
func noKeyIn(t *testing.T, f *cloudFake, c computer, results ...result) {
	t.Helper()
	for _, r := range results {
		if strings.Contains(r.out+r.errOut, f.key) {
			t.Errorf("the key was printed: %+v", r)
		}
	}
	if err := filepath.WalkDir(c["HOME"], func(name string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) { // a server at work may take its files away
			return nil
		}
		// Windows does not let anyone read what is locked. These hold no text.
		if ext := filepath.Ext(name); err != nil || !d.Type().IsRegular() || d.Name() == "lock" || ext == ".lock" || strings.HasSuffix(ext, "-shm") {
			return err
		}
		data, err := os.ReadFile(name)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || !bytes.Contains(data, []byte(f.key)) {
			return err
		}
		if filepath.Dir(name) != filepath.Join(c["BONITO_HOME"], "cloud") {
			t.Errorf("the key is in %s", name)
		}
		return privatefile.CheckFile(name)
	}); err != nil {
		t.Error(err)
	}
}

var bigText = strings.Repeat("a large file does not fit in the database\n", 8000)

func TestCloudTwoComputers(t *testing.T) {
	f := newCloud(t)
	a := newComputer(t)
	a.up(t)
	a.put(t, "Drive:note.txt", "hello\n")
	a.put(t, "Drive:big.txt", bigText)
	a.ok(t, "share", "on")
	first := mustConnect(t, f, a, project)
	for _, want := range []string{"abcdefgh.supabase.co", "bonito cloud connect " + project, "only on your own computers"} {
		if !strings.Contains(first.out, want) {
			t.Errorf("connect does not say %q: %s", want, first.out)
		}
	}
	if got := a.ok(t, "cat", "Drive:note.txt").out; got != "hello\n" {
		t.Fatalf("on the first computer: %q", got)
	}
	if s := a.status(t); s.Sharing == nil || !s.Sharing.Share || s.Here.Cloud == nil || s.Here.Cloud.Address != project {
		t.Fatalf("the setting of the place is lost: %+v", s)
	}
	again := mustConnect(t, f, a)
	if !strings.Contains(again.out, "is connected to") || strings.Contains(again.out, "old key") {
		t.Fatalf("again: %+v", again)
	}

	b := newComputer(t)
	second := mustConnect(t, f, b, project)
	if !strings.Contains(second.errOut, "Signed this computer in as") || strings.Contains(second.out, "put aside") {
		t.Fatalf("second: %+v", second)
	}
	if got := b.ok(t, "ls").out; !strings.Contains(got, "note.txt") {
		t.Fatalf("ls: %s", got)
	}
	if got := b.ok(t, "cat", "Drive:big.txt").out; got != bigText {
		t.Fatalf("%d bytes of the large file", len(got))
	}
	// The same person, with a sign-in of its own.
	if a.me(t).User.ID != b.me(t).User.ID || a.me(t).Token.ID == b.me(t).Token.ID || a.saved(t).Token == b.saved(t).Token {
		t.Fatal("the second computer has no sign-in of its own")
	}
	if b.status(t).Sharing.Share {
		t.Error("the second computer took over the sharing of the first")
	}
	if secret := strings.TrimSpace(b.ok(t, "token", "create", "--label", "robot").out); secret == "" {
		t.Error("no token for an agent")
	}
	var tokens []api.TokenInfo
	if err := json.Unmarshal([]byte(b.ok(t, "token", "list", "--json").out), &tokens); err != nil {
		t.Fatal(err)
	}
	for _, token := range tokens {
		if token.Label != "robot" {
			continue
		}
		if r := b.ok(t, "token", "revoke", token.ID); !strings.Contains(r.out, "One that is offline goes on") {
			t.Errorf("revoking does not say when it works: %+v", r)
		}
	}

	// It comes back by itself, with the saved key.
	b.ok(t, "down")
	b.up(t)
	if s := b.status(t); s.Here == nil || s.Here.Cloud == nil {
		t.Fatalf("%+v", s.Here)
	}
	noKeyIn(t, f, a, first, again, a.ok(t, "status"), a.ok(t, "status", "--json"), a.ok(t, "cloud", "status", "--json"))
	noKeyIn(t, f, b, second, b.ok(t, "cloud", "status"))
	if _, err := os.Stat(filepath.Join(b.dir(), signInFile)); err == nil {
		t.Error("the next up signs in again")
	}

	// A backup has neither the key nor a word of the project.
	backup := filepath.Join(t.TempDir(), "backup")
	a.ok(t, "admin", "backup", backup)
	noKeyIn(t, f, computer{"HOME": backup})
	if p, err := cloud.Of(backup); p != nil || err != nil {
		t.Errorf("the backup is connected: %+v %v", p, err)
	}
}

func TestCloudJoinsOverAnUnusedDrive(t *testing.T) {
	f := newCloud(t)
	a := newComputer(t)
	a.up(t, "--drive", "Work")
	a.put(t, "Work:note.txt", "hello\n")
	mustConnect(t, f, a, project)

	b := newComputer(t)
	b.up(t) // makes an empty drive called Drive
	r := mustConnect(t, f, b, project)
	if strings.Contains(r.out, "put aside") || b.config(t).Default != "local/Work" || len(b.config(t).Servers) != 1 {
		t.Fatalf("%+v %+v", r, b.config(t))
	}
	if got := b.ok(t, "cat", "Work:note.txt").out; got != "hello\n" {
		t.Fatalf("%q", got)
	}
	left, err := filepath.Glob(filepath.Join(b.dir(), "*-*"))
	if err != nil || slices.ContainsFunc(left, func(name string) bool {
		return strings.Contains(name, "connecting-") || strings.Contains(name, "before-cloud-")
	}) {
		t.Fatalf("left over: %q %v", left, err)
	}
}

// Someone may connect right after an update, before the server ran again.
func TestCloudAfterAnUpdate(t *testing.T) {
	f := newCloud(t)
	a := newComputer(t)
	a.up(t)
	a.put(t, "note.txt", "hello\n")
	a.ok(t, "down")
	db, err := sql.Open("sqlite", filepath.Join(a.dir(), "bonito.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`DROP TABLE named; DROP TABLE dropped; PRAGMA user_version = 7`)
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	mustConnect(t, f, a, project)
	if got := a.ok(t, "cat", "note.txt").out; got != "hello\n" {
		t.Fatalf("%q", got)
	}
}

func TestCloudRefusesKeys(t *testing.T) {
	f := newCloud(t)
	a := newComputer(t)
	a.up(t)
	unchanged := func(r result, says string) {
		t.Helper()
		if r.status == 0 || !strings.Contains(r.errOut, says) {
			t.Errorf("want %q: %+v", says, r)
		}
		if a.place(t) != nil {
			t.Error("the folder is connected")
		}
		if left, _ := os.ReadDir(filepath.Join(a["BONITO_HOME"], "cloud")); len(left) != 0 {
			t.Error("a key was saved")
		}
		if len(f.projects) != 0 {
			t.Error("something reached the project")
		}
	}
	const wrong = "sb_secret_wrong"
	r := bonito(a, wrong+"\n", "cloud", "connect", project, "--key-stdin")
	unchanged(r, "does not take that key")
	if strings.Contains(r.out+r.errOut, wrong) {
		t.Errorf("the wrong key was printed: %+v", r)
	}
	unchanged(bonito(a, "sb_publishable_x\n", "cloud", "connect", project, "--key-stdin"), "publishable key")
	unchanged(a.run("cloud", "connect", project), cloudKeyVar)
	r = a.run("cloud", "connect", project, f.key)
	unchanged(r, "asks for the key")
	noKeyIn(t, f, a, r)
	r = a.run("cloud", "connect", f.key)
	unchanged(r, "That is a key")
	noKeyIn(t, f, a, r)
	unchanged(bonito(a, f.key+"\n", "cloud", "connect", "--key-stdin"), "project URL")

	f.http.Close()
	r = f.connect(a, project)
	unchanged(r, "Cannot reach abcdefgh.supabase.co")
	noKeyIn(t, f, a, r)
	if a.status(t).Here.Cloud != nil {
		t.Error("the server is connected")
	}
}

func TestCloudAsksAPerson(t *testing.T) {
	f := newCloud(t)
	a := newComputer(t)
	a.up(t)
	old := isTerminal
	isTerminal = func(io.Reader) bool { return true }
	defer func() { isTerminal = old }()
	// The files may be on the other computer.
	r := bonito(a, project+"\n"+f.key+"\nn\n", "cloud", "connect")
	if r.status == 0 || !strings.Contains(r.errOut, "connect that one first") || a.place(t) != nil {
		t.Fatalf("%+v", r)
	}
	r = bonito(a, project+"\n"+f.key+"\ny\n", "cloud", "connect")
	if r.status != 0 || !strings.Contains(r.errOut, "Project URL: ") || !strings.Contains(r.errOut, "Secret key (it is not shown): ") {
		t.Fatalf("%+v", r)
	}
	noKeyIn(t, f, a, r)

	// The key was changed in the project. Only the new one is asked for.
	f.mu.Lock()
	before := f.key
	f.key = "sb_secret_" + rand.Text()
	f.mu.Unlock()
	r = bonito(a, "\n"+f.key+"\n", "cloud", "connect")
	if r.status != 0 || !strings.Contains(r.errOut, "Project URL ["+project+"]: ") || !strings.Contains(r.out, "key you entered is saved") ||
		!strings.Contains(r.out, "remove sign-ins you do not know") {
		t.Fatalf("%+v", r)
	}
	noKeyIn(t, f, a, r)
	saved, err := cloud.Load(a["BONITO_HOME"], a.dir())
	if err != nil || saved.Key != f.key || saved.Key == before {
		t.Fatalf("the new key is not saved: %v", err)
	}
}

func TestCloudS3FromTheEnvironment(t *testing.T) {
	f := newCloud(t)
	a := newComputer(t)
	const address = "s3://files/bonito?endpoint=https%3A%2F%2Fr2.example&region=auto"
	a["AWS_ACCESS_KEY_ID"], a["AWS_SECRET_ACCESS_KEY"] = "id1", f.key
	r := a.ok(t, "cloud", "connect", "--json", address)
	var made cloudResult
	if err := json.Unmarshal([]byte(r.out), &made); err != nil || made.Address != address || made.Brought != "up" || made.Drive != "Drive" {
		t.Fatalf("%+v %v", made, err)
	}
	noKeyIn(t, f, a, r)
}

func TestCloudTwoSetsOfDrives(t *testing.T) {
	f := newCloud(t)
	a, b := newComputer(t), computer(nil)
	a.up(t)
	a.put(t, "Drive:note.txt", "from a\n")
	mustConnect(t, f, a, project)

	b = newComputer(t)
	b.up(t)
	b.put(t, "Drive:note.txt", "from b\n")
	token := b.saved(t).Token
	r := f.connect(b, project)
	for _, want := range []string{"Nothing was changed", "cloud connect --set-aside " + project + "\n", "empty project", "bonito export"} {
		if r.status == 0 || !strings.Contains(r.errOut, want) {
			t.Errorf("want %q: %+v", want, r)
		}
	}
	if got := b.ok(t, "cat", "Drive:note.txt").out; got != "from b\n" || b.place(t) != nil || b.saved(t).Token != token {
		t.Fatalf("something changed: %q", got)
	}
	noKeyIn(t, f, b, r)

	// Its folder is free for the drive that comes, and one of another server stays.
	home := filepath.Join(filepath.Dir(b.dir()), mountsFolder)
	gone, other := mountRecord{state: filepath.Join(home, "one"), Server: b.saved(t).Name, DriveID: "drv_one"}, mountRecord{state: filepath.Join(home, "two"), Server: "elsewhere", DriveID: "drv_two"}
	for _, m := range []mountRecord{gone, other} {
		if err := errors.Join(os.MkdirAll(m.state, 0o700), m.save()); err != nil {
			t.Fatal(err)
		}
	}
	r = mustConnect(t, f, b, project, "--set-aside")
	if left := everyMount(filepath.Dir(home)); len(left) != 1 || left[0].DriveID != "drv_two" {
		t.Errorf("%+v", left)
	}
	if got := b.ok(t, "cat", "Drive:note.txt").out; got != "from a\n" {
		t.Fatalf("%q", got)
	}
	found := regexp.MustCompile(`put aside in (.*)\n`).FindStringSubmatch(r.out)
	if found == nil {
		t.Fatalf("%+v", r)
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
	if e, err := d.Stat(t.Context(), "note.txt"); err != nil || e.Size != 7 {
		t.Fatalf("the earlier drive: %+v %v", e, err)
	}
}

func TestCloudUploadInterrupted(t *testing.T) {
	f := newCloud(t)
	a := newComputer(t)
	a.up(t)
	a.put(t, "Drive:one.txt", bigText)
	a.put(t, "Drive:two.txt", bigText+"more\n")

	// Ctrl-C once the first large file is there.
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var puts atomic.Int32
	f.fail(func(call, name string) error {
		if call == "put" && strings.HasPrefix(name, "blocks/") {
			if puts.Add(1) == 2 {
				for range 1000 { // until the other one is noted
					if noted, _ := os.ReadFile(filepath.Join(a.dir(), "sending")); bytes.Count(noted, []byte("\n")) > 1 {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				stop()
				return remote.ErrUnavailable
			}
		}
		return nil
	})
	var out, errOut bytes.Buffer
	env := Env{Stdin: strings.NewReader(f.key + "\n"), Stdout: &out, Stderr: &errOut, Getenv: func(k string) string { return a[k] }}
	status := run(ctx, env, []string{"cloud", "connect", "--key-stdin", project})
	r := result{status, out.String(), errOut.String()}
	if status == 0 || !strings.Contains(r.errOut, "Stopped. Your drives are only on this computer") {
		t.Fatalf("%+v", r)
	}
	noKeyIn(t, f, a, r)
	if a.place(t) != nil || !a.status(t).Running {
		t.Fatal("the drive did not come back")
	}
	a.put(t, "Drive:three.txt", "written after that\n")

	f.fail(func(call, name string) error {
		if call == "put" && strings.HasPrefix(name, "blocks/") {
			puts.Add(1)
		}
		return nil
	})
	puts.Store(0)
	mustConnect(t, f, a, project)
	if n := puts.Load(); n != 1 { // the other large file
		t.Errorf("%d uploads", n)
	}
	b := newComputer(t)
	mustConnect(t, f, b, project)
	if got := b.ok(t, "cat", "Drive:three.txt").out + b.ok(t, "cat", "Drive:two.txt").out; got != "written after that\n"+bigText+"more\n" {
		t.Fatalf("%d bytes", len(got))
	}
}

// The computer went down while the drives were on their way.
func TestCloudUploadKilled(t *testing.T) {
	f := newCloud(t)
	a := newComputer(t)
	a.up(t)
	a.put(t, "Drive:note.txt", "hello\n")
	a.ok(t, "down")
	set := cloud.Settings{Address: project, Key: f.key}
	link := cloud.NewLink("", "", set, quietLog)
	defer link.Close()
	id, empty, err := link.Look(t.Context())
	if err != nil || !empty {
		t.Fatal(empty, err)
	}
	sending := func() {
		t.Helper()
		if err := errors.Join(cloud.Save(a["BONITO_HOME"], a.dir(), set), cloud.Place{ID: id, Address: project, Step: cloud.Sending}.Save(a.dir())); err != nil {
			t.Fatal(err)
		}
	}

	// Nobody can say how far it came.
	sending()
	f.fail(func(string, string) error { return remote.ErrUnavailable })
	r := a.run("up")
	if r.status == 0 || !strings.Contains(r.errOut, "bonito cloud disconnect") {
		t.Fatalf("%+v", r)
	}
	if r := a.ok(t, "cloud", "status"); !strings.Contains(r.out, "was interrupted") {
		t.Fatalf("%+v", r)
	}
	a.ok(t, "cloud", "disconnect")
	if got := a.ok(t, "cat", "Drive:note.txt").out; got != "hello\n" || a.place(t) != nil {
		t.Fatalf("%q", got)
	}
	a.ok(t, "down")

	// The project is still empty.
	f.fail(nil)
	sending()
	a.up(t)
	if a.place(t) != nil || a.status(t).Here.Cloud != nil {
		t.Fatal("still connected")
	}
	noKeyIn(t, f, a)
	a.ok(t, "down")

	// It had arrived.
	sending()
	if err := cloud.Fill(a.dir(), store.Options{Shared: link, Log: quietLog}); err != nil {
		t.Fatal(err)
	}
	a.up(t)
	if p := a.place(t); p == nil || p.Step != cloud.Connected || a.status(t).Here.Cloud == nil {
		t.Fatalf("%+v", p)
	}
}

func TestCloudDownloadInterrupted(t *testing.T) {
	f := newCloud(t)
	a := newComputer(t)
	a.up(t)
	a.put(t, "Drive:one.txt", bigText)
	a.put(t, "Drive:two.txt", bigText+"more\n")
	mustConnect(t, f, a, project)

	b := newComputer(t)
	b.up(t)
	before := b.saved(t)
	f.fail(func(call, name string) error {
		if call == "get" && strings.HasPrefix(name, "chunks/") {
			return remote.ErrUnavailable
		}
		return nil
	})
	r := f.connect(b, project)
	if r.status == 0 || !strings.Contains(r.errOut, "Nothing was changed on this computer") {
		t.Fatalf("%+v", r)
	}
	noKeyIn(t, f, b, r)
	if b.place(t) != nil || b.saved(t) != before || !b.status(t).Running {
		t.Fatal("something changed")
	}
	f.fail(nil)
	mustConnect(t, f, b, project)
	if got := b.ok(t, "cat", "Drive:two.txt").out; got != bigText+"more\n" {
		t.Fatalf("%d bytes", len(got))
	}
}

func TestCloudDisconnect(t *testing.T) {
	f := newCloud(t)
	a := newComputer(t)
	if r := a.ok(t, "cloud", "disconnect"); !strings.Contains(r.out, "not connected") {
		t.Fatalf("%+v", r)
	}
	a.up(t)
	a.put(t, "Drive:note.txt", "hello\n")
	a.put(t, "Drive:big.txt", bigText)
	a.ok(t, "share", "on")
	mustConnect(t, f, a, project)
	objects := func() (names []string) {
		f.project(project).List(t.Context(), "", "", func(o remote.Object) error { names = append(names, o.Name); return nil })
		return names
	}
	had := objects()

	r := a.ok(t, "cloud", "disconnect")
	noKeyIn(t, f, a, r)
	if a.place(t) != nil || a.status(t).Here.Cloud != nil || !a.status(t).Sharing.Share {
		t.Fatalf("%+v", a.status(t))
	}
	if left, _ := os.ReadDir(filepath.Join(a["BONITO_HOME"], "cloud")); len(left) != 0 {
		t.Error("the key is still saved")
	}
	if _, err := os.Stat(a.dir() + ".leaving"); err == nil {
		t.Error("the copy was left")
	}
	if got := a.ok(t, "cat", "Drive:big.txt").out; got != bigText {
		t.Fatalf("%d bytes", len(got))
	}
	a.put(t, "Drive:note.txt", "only here\n")
	a.ok(t, "admin", "verify")
	if !slices.Equal(had, objects()) {
		t.Errorf("the project changed: %q, was %q", objects(), had)
	}

	// Both sides may have gone on, so going back needs a choice.
	if r := f.connect(a, project); r.status == 0 || !strings.Contains(r.errOut, "--set-aside") {
		t.Fatalf("%+v", r)
	}
}

func TestCloudDisconnectWithoutLargeFiles(t *testing.T) {
	f := newCloud(t)
	a := newComputer(t)
	a.up(t)
	a.put(t, "Drive:note.txt", "hello\n")
	a.put(t, "Drive:big.txt", "earlier "+bigText)
	a.put(t, "Drive:big.txt", bigText)
	mustConnect(t, f, a, project)
	// The engine may keep a large file only in the project.
	a.ok(t, "down")
	if err := os.RemoveAll(filepath.Join(a.dir(), "blocks")); err != nil {
		t.Fatal(err)
	}
	f.fail(func(call, name string) error {
		if call == "get" && strings.HasPrefix(name, "blocks/") {
			return remote.ErrUnavailable
		}
		return nil
	})
	a.up(t)
	if r := a.run("cloud", "disconnect"); r.status == 0 || a.place(t) == nil || !a.status(t).Running {
		t.Fatalf("%+v", r)
	}
	r := a.run("cloud", "disconnect", "--without-missing")
	if r.status == 0 || !strings.Contains(r.errOut, "will be missing here:\n  Drive:big.txt\n  Drive:big.txt (an earlier version)\n") || !strings.Contains(r.errOut, "--yes") || a.place(t) == nil {
		t.Fatalf("%+v", r)
	}
	r = a.ok(t, "cloud", "disconnect", "--without-missing", "--yes")
	if !strings.Contains(r.out, "Everything but") || a.ok(t, "cat", "Drive:note.txt").out != "hello\n" {
		t.Fatalf("%+v", r)
	}
	if a.run("cat", "Drive:big.txt").status == 0 {
		t.Fatal("the large file is there")
	}
}

// Commands that write to the data go through its server, which has the log.
func TestCloudAdmin(t *testing.T) {
	f := newCloud(t)
	a := newComputer(t)
	a.up(t)
	a.put(t, "Drive:note.txt", "hello\n")
	mustConnect(t, f, a, project)
	a.ok(t, "admin", "limit", "Drive", "5MB")
	if r := a.ok(t, "admin", "drives"); !strings.Contains(r.out, "5.0 MB") {
		t.Fatalf("%+v", r)
	}
	a.ok(t, "admin", "upload-limit", "none")
	a.ok(t, "admin", "verify")
	id := strings.Fields(strings.Split(a.ok(t, "admin", "drives").out, "\n")[1])
	a.ok(t, "drive", "create", "Other")
	a.ok(t, "drive", "delete", "--yes", "Other")
	a.ok(t, "admin", "undelete", "Other")
	a.ok(t, "drive", "delete", "--yes", "Other")
	a.ok(t, "admin", "purge", "--yes", "Other")
	if r := a.run("admin", "limit", "Nothing", "5MB"); r.status != ExitNotFound {
		t.Fatalf("%+v of %q", r, id)
	}
	if err := config.Update(func(k string) string { return a[k] }, func(c *config.Config) error { c.Servers, c.Default = nil, ""; return nil }); err != nil {
		t.Fatal(err)
	}
	a.ok(t, "admin", "sign-in")
	if got := a.ok(t, "cat", "Drive:note.txt").out; got != "hello\n" {
		t.Fatalf("%q", got)
	}
	if r := a.run("follow", "add", "--yes"); r.status == 0 || !strings.Contains(r.errOut, "bonito cloud disconnect") {
		t.Fatalf("a copy of shared data: %+v", r)
	}
	a.ok(t, "down")
	if r := a.run("admin", "limit", "Drive", "none"); r.status == 0 || !strings.Contains(r.errOut, "bonito up") {
		t.Fatalf("wrote without the server: %+v", r)
	}
}

func TestCloudTroubleIsShown(t *testing.T) {
	f := newCloud(t)
	a := newComputer(t)
	a.up(t)
	mustConnect(t, f, a, project)
	a.ok(t, "down")

	// The server is in this process, to have its link.
	set, err := cloud.Load(a["BONITO_HOME"], a.dir())
	if err != nil {
		t.Fatal(err)
	}
	link := cloud.NewLink(a.dir(), a.place(t).ID, set, quietLog)
	s, err := server.New(server.Config{Data: a.dir(), Name: "Studio", Cloud: link, Log: quietLog})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	ready, ended := make(chan error, 1), make(chan error, 1)
	run := runInfo{PID: os.Getpid(), Instance: rand.Text(), Started: time.Now()}
	env := Env{Stdout: io.Discard, Stderr: io.Discard, Getenv: func(k string) string { return a[k] }}
	go func() {
		ended <- s.Serve(ctx, server.Listen{Local: "127.0.0.1:0", Instance: run.Instance, Ready: func(local string) error {
			run.URL = local
			err := errors.Join(signInHere(ctx, env, s, a.dir(), local, "Drive"), writeRun(a.dir(), run))
			ready <- err
			return err
		}})
	}()
	defer func() {
		stop()
		<-ended
		os.Remove(filepath.Join(a.dir(), runFile))
	}()
	if err := <-ready; err != nil {
		t.Fatal(err)
	}
	report := func() (out cloudReport) {
		t.Helper()
		if err := json.Unmarshal([]byte(a.ok(t, "cloud", "status", "--json").out), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	b := newComputer(t) // signing it in is a change
	mustConnect(t, f, b, project)
	next := s.Store.Shared().Seq
	if err := s.Store.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if r := report(); !r.Connected || !r.Running || r.Problem != "" || r.LastReceived.IsZero() || !r.OfflineSince.IsZero() || r.Waiting != 0 {
		t.Fatalf("%+v", r)
	}
	if out := a.ok(t, "cloud", "status").out; !strings.Contains(out, "Last change received: just now") || !strings.Contains(out, "Nothing waits") {
		t.Fatal(out)
	}

	f.fail(func(string, string) error { return remote.ErrUnavailable })
	link.Read(ctx, next+100)
	if r := report(); r.Problem != cloud.Offline || r.OfflineSince.IsZero() || !strings.Contains(r.Message, "offline") {
		t.Fatalf("%+v", r)
	}
	for _, args := range [][]string{{"status"}, {"cloud", "status"}, {"up"}} {
		if r := a.ok(t, args...); !strings.Contains(r.out, "This computer is offline") {
			t.Errorf("%q does not say so: %s", args, r.out)
		}
	}
	me, err := client.New(clientConfig(a.saved(t))).Me(ctx)
	if err != nil || !strings.Contains(me.Server.Notice, "offline") {
		t.Fatalf("%+v %v", me.Server, err)
	}
	var said bytes.Buffer
	env.Stdout = &said
	tellNotice(ctx, env, a.saved(t).Name)
	if !strings.Contains(said.String(), "Note: This computer is offline") {
		t.Errorf("mount says %q", said.String())
	}

	f.fail(nil)
	f.mu.Lock()
	f.key = "sb_secret_" + rand.Text()
	f.mu.Unlock()
	link.Read(ctx, next+100)
	if r := report(); r.Problem != cloud.BadKey || !r.OfflineSince.IsZero() || r.ProblemSince.IsZero() {
		t.Fatalf("%+v", r)
	}
	if r := a.ok(t, "status"); !strings.Contains(r.out, "Run bonito cloud connect and enter the new one") || strings.Contains(r.out, set.Key) {
		t.Fatalf("%+v", r)
	}
	if _, err := s.Store.Setting(ctx, "x"); api.CodeOf(err) == api.CodeUnavailable {
		t.Fatal(err)
	}
}

func TestCloudCommandsTakeTurns(t *testing.T) {
	a := newComputer(t)
	if err := os.MkdirAll(a.dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := tryLock(filepath.Join(a.dir(), cloudLock))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if r := a.run("cloud", "disconnect"); r.status == 0 || !strings.Contains(r.errOut, "Another bonito cloud command") {
		t.Fatalf("%+v", r)
	}
}

// The large files that a computer had before stay until its person says
// otherwise, and go only when the project has them.
func TestCloudSpace(t *testing.T) {
	f := newCloud(t)
	a := newComputer(t)
	a.up(t)
	a.put(t, "Drive:big.txt", bigText)
	if r := a.run("cloud", "space"); r.status == 0 || !strings.Contains(r.errOut, "Not connected") {
		t.Fatalf("%+v", r)
	}
	if r := mustConnect(t, f, a, project); !strings.Contains(r.out, "bonito cloud space") {
		t.Errorf("connecting does not say how to get the space back: %s", r.out)
	}
	space := func(args ...string) (s store.Space) {
		t.Helper()
		if err := json.Unmarshal([]byte(a.ok(t, append([]string{"cloud", "space", "--json"}, args...)...).out), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	size := int64(len(bigText))
	if s := space(); s.Earlier != size || s.Database == 0 || s.Most == 0 {
		t.Fatalf("%+v", s)
	}
	if r := a.run("cloud", "space", "--keep", "0"); r.status != 2 || !strings.Contains(r.errOut, "whole number of GB") {
		t.Errorf("--keep 0 looks as if it did something: %+v", r)
	}
	var objects []string
	bucket := f.project(project)
	if err := bucket.List(t.Context(), "blocks/", "", func(o remote.Object) error { objects = append(objects, o.Name); return nil }); err != nil || len(objects) != 1 {
		t.Fatal(objects, err)
	}
	r, err := bucket.Get(t.Context(), objects[0], 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(r)
	if err := errors.Join(err, r.Close(), bucket.Delete(t.Context(), objects[0])); err != nil {
		t.Fatal(err)
	}
	if s := space("--keep", "2"); s.Earlier != size || s.Most != 2e9 {
		t.Fatalf("the only copy went: %+v", s)
	}
	if err := bucket.Put(t.Context(), objects[0], data); err != nil {
		t.Fatal(err)
	}
	if s := space("--keep", "2"); s.Earlier != 0 {
		t.Fatalf("%+v", s)
	}
	if got := a.ok(t, "cat", "Drive:big.txt").out; got != bigText {
		t.Fatal("the file cannot be read")
	}
	a.ok(t, "down")
	a.up(t)
	if s := space(); s.Most != 2e9 || s.Kept != size {
		t.Fatalf("after a restart: %+v", s)
	}
	env := Env{Getenv: func(k string) string { return a[k] }}
	// A tunnel to a server elsewhere has an address of this computer too.
	if err := config.Update(env.Getenv, func(c *config.Config) error {
		c.Servers = append(c.Servers, config.Server{Name: "tunnel", URL: "http://127.0.0.1:1", Token: "bon_x"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := (mountRecord{Server: "tunnel"}).cacheSize(env); got != 0 {
		t.Errorf("a folder of a server elsewhere keeps only %d", got)
	}
	name := a.saved(t).Name
	if got := (mountRecord{Server: name}).cacheSize(env); got != sharedMountCache {
		t.Errorf("a folder keeps %d beside its server", got)
	}
	if got := (mountRecord{Server: name, Cache: 5}).cacheSize(env); got != 5 {
		t.Errorf("--cache is not used: %d", got)
	}
}

// Connecting asks whether the old copies go, and nothing goes without a yes.
func TestConnectOffersSpace(t *testing.T) {
	size := int64(len(bigText))
	first := func(t *testing.T) (*cloudFake, computer) {
		f, a := newCloud(t), newComputer(t)
		a.up(t)
		a.put(t, "Drive:big.txt", bigText)
		return f, a
	}
	left := func(t *testing.T, a computer) int64 {
		t.Helper()
		var s store.Space
		if err := json.Unmarshal([]byte(a.ok(t, "cloud", "space", "--json").out), &s); err != nil {
			t.Fatal(err)
		}
		return s.Earlier
	}
	const question = "Remove the old copies now? [y/N]"
	t.Run("script", func(t *testing.T) {
		f, a := first(t)
		if r := mustConnect(t, f, a, project); strings.Contains(r.errOut, question) || !strings.Contains(r.out, readable(size)) || !strings.Contains(r.out, "bonito cloud space --keep") {
			t.Errorf("%+v", r)
		}
		if got := left(t, a); got != size {
			t.Errorf("%d are left", got)
		}
	})
	t.Run("flag", func(t *testing.T) {
		f, a := first(t)
		var out cloudResult
		if err := json.Unmarshal([]byte(mustConnect(t, f, a, "--free-space", "--json", project).out), &out); err != nil || out.Freed != size || out.OldCopies != 0 {
			t.Errorf("%+v %v", out, err)
		}
		if got := left(t, a); got != 0 {
			t.Errorf("%d are left", got)
		}
		if got := a.ok(t, "cat", "Drive:big.txt").out; got != bigText {
			t.Error("the file cannot be read")
		}
	})
	for answer, want := range map[string]int64{"y\n": 0, "\n": size, "": size} {
		t.Run(fmt.Sprintf("answer %q", answer), func(t *testing.T) {
			f, a := first(t)
			atTerminal(t)
			a[cloudKeyVar] = f.key
			r := bonito(a, answer, "cloud", "connect", project)
			delete(a, cloudKeyVar)
			if r.status != 0 || !strings.Contains(r.errOut, question) || !strings.Contains(r.errOut, readable(size)) || !strings.Contains(r.errOut, "internet") {
				t.Fatalf("%+v", r)
			}
			if got := left(t, a); got != want {
				t.Errorf("%d are left", got)
			}
		})
	}
}

func TestUnfinishedUpdateIsShown(t *testing.T) {
	var out strings.Builder
	printCloud(&out, &cloud.State{Address: project, Upgrade: true})
	if !strings.Contains(out.String(), "update of Bonito on this computer is not finished") {
		t.Fatal(out.String())
	}
}

// A server without a bucket has no use for the keys of S3.
func TestBucketOf(t *testing.T) {
	dir := t.TempDir()
	of := func() string {
		t.Helper()
		got, err := store.BucketOf(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := of(); got != "" {
		t.Fatal(got)
	}
	s, err := store.Open(dir, store.Options{Log: quietLog})
	if err != nil {
		t.Fatal(err)
	}
	if got := of(); got != "" {
		t.Fatal(got)
	}
	if err := errors.Join(s.SetSetting(t.Context(), "bucket", "s3://x"), s.Close()); err != nil {
		t.Fatal(err)
	}
	if got := of(); got != "s3://x" {
		t.Fatal(got)
	}
}
