// Package cloud drives the real bonito binary on several computers that share
// their drives through one storage project.
package cloud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/config"
)

var (
	binary    string
	raceBuild bool // then the bonito that runs is checked for races too
	writing   = flag.Duration("writing", 25*time.Second, "how long computers write while they are killed")
)

func TestMain(m *testing.M) {
	flag.Parse()
	if testing.Short() {
		return
	}
	dir, err := os.MkdirTemp("", "bonito-cloud-")
	if err != nil {
		panic(err)
	}
	binary = filepath.Join(dir, "bonito")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	args := []string{"build", "-o", binary}
	if raceBuild {
		args = append(args, "-race")
	}
	code := 1
	build := exec.Command("go", append(args, "github.com/bonito-labs/drive/cmd/bonito")...)
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "%s%v\n", out, err)
	} else {
		code = m.Run()
	}
	os.RemoveAll(dir)
	os.Exit(code)
}

// computer has its own home, data folder and server.
type computer struct {
	t          *testing.T
	name, home string
}

func newComputer(t *testing.T, name string) *computer {
	home, err := os.MkdirTemp("", "bonito-"+name+"-")
	if err != nil {
		t.Fatal(err)
	}
	c := &computer{t, name, home}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	// A file where the folder of the drive would be keeps up from mounting one.
	err = errors.Join(os.MkdirAll(c.data(), 0o700),
		os.WriteFile(filepath.Join(c.data(), "listen"), []byte(l.Addr().String()+"\n"), 0o600),
		os.WriteFile(filepath.Join(home, "Bonito"), nil, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.run("", "unmount", "--all")
		c.run("", "down")
		log, _ := os.ReadFile(filepath.Join(c.data(), "server.log"))
		if bytes.Contains(log, []byte("WARNING: DATA RACE")) {
			t.Error(name, "has a data race")
		}
		if t.Failed() {
			t.Logf("log of %s:\n%s", name, log[max(0, len(log)-5000):])
		}
		os.RemoveAll(home)
	})
	return c
}

func (c *computer) data() string { return filepath.Join(c.home, "settings", "server") }

type result struct {
	status   int
	out, err string
}

func (c *computer) run(in string, args ...string) result {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = []string{"HOME=" + c.home, "BONITO_HOME=" + filepath.Join(c.home, "settings"), "BONITO_NOBROWSE=1",
		"USERPROFILE=" + c.home, "TMP=" + c.home, "TEMP=" + c.home, "PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.Getenv("TMPDIR")}
	cmd.Stdin = strings.NewReader(in)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	status := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		status = exit.ExitCode()
	} else if err != nil {
		status = -1
	}
	return result{status, out.String(), errs.String()}
}

func (c *computer) ok(args ...string) string {
	c.t.Helper()
	r := c.run("", args...)
	if r.status != 0 {
		c.t.Fatalf("%s: bonito %s: %+v", c.name, strings.Join(args, " "), r)
	}
	return r.out
}

func (c *computer) connect(s *storage) {
	c.t.Helper()
	if r := c.run(s.typed(), "cloud", "connect", "--key-stdin", s.url); r.status != 0 {
		c.t.Fatalf("%s: cloud connect: %+v", c.name, r)
	}
}

type report struct {
	Connected, Running bool
	Problem, Message   string
}

func (c *computer) cloud() report {
	c.t.Helper()
	var r report
	got := c.run("", "cloud", "status", "--json")
	if err := json.Unmarshal([]byte(got.out), &r); err != nil {
		c.t.Fatal(c.name, err, got)
	}
	return r
}

// kill ends the server as a power cut does.
func (c *computer) kill() {
	c.t.Helper()
	var run struct {
		PID int
		URL string
	}
	data, err := os.ReadFile(filepath.Join(c.data(), "run.json"))
	if err = errors.Join(err, json.Unmarshal(data, &run)); err != nil {
		c.t.Fatal(err)
	}
	p, err := os.FindProcess(run.PID)
	if err == nil {
		err = p.Kill()
	}
	if err != nil {
		c.t.Fatal(err)
	}
	eventually(c.t, c.name+" is gone", func() bool { return c.run("", "health", strings.TrimPrefix(run.URL, "http://")).status != 0 })
}

// restart may take longer than up waits when the computer is very busy.
func (c *computer) restart() {
	c.t.Helper()
	for end := time.Now().Add(2 * time.Minute); ; {
		r := c.run("", "up")
		if r.status == 0 {
			return
		}
		if !strings.Contains(r.err, "did not answer in time") || time.Now().After(end) {
			c.t.Errorf("%s does not start: %+v", c.name, r)
			return
		}
		c.t.Logf("%s starts slowly: %s", c.name, r.err)
	}
}

type drive struct{ api.Drive }

func (c *computer) drive() drive {
	c.t.Helper()
	cfg, err := config.Load(func(k string) string {
		if k == "BONITO_HOME" {
			return filepath.Join(c.home, "settings")
		}
		return ""
	})
	if err != nil {
		c.t.Fatal(err)
	}
	s, _, err := cfg.Pick("")
	if err != nil {
		c.t.Fatal(err)
	}
	var d drive
	account := client.New(client.Config{URL: s.URL, Token: s.Token, Fingerprint: s.Fingerprint})
	// The writers ask while the server is down.
	if d.Drive, err = account.Open(context.Background(), "Drive"); err != nil {
		d.Drive = nil
	}
	return d
}

func (d drive) read(path string) (api.Entry, []byte, error) {
	e, err := d.Stat(context.Background(), path)
	if err != nil {
		return e, nil, err
	}
	return api.ReadFile(context.Background(), d, e.ID, e.Rev, 64<<20)
}

func (d drive) save(path string, base int64, data []byte) (api.CommitResult, error) {
	ctx := context.Background()
	content, err := client.Upload(ctx, d, bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return api.CommitResult{}, err
	}
	return d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: path, Base: base, Content: content, OnConflict: api.Copy}}})
}

func (d drive) put(t *testing.T, path string, base int64, data []byte) api.CommitResult {
	t.Helper()
	r, err := d.save(path, base, data)
	if err != nil {
		t.Fatal(path, err)
	}
	return r
}

func (d drive) shows(t *testing.T, path string, want []byte) api.Entry {
	t.Helper()
	var e api.Entry
	eventually(t, path+" arrives", func() bool {
		got, data, err := d.read(path)
		e = got
		return err == nil && bytes.Equal(data, want)
	})
	return e
}

// tree is every file with its content.
func (d drive) tree(t *testing.T) map[string]string {
	t.Helper()
	files, after := map[string]string{}, ""
	for {
		page, err := d.List(context.Background(), api.ListOptions{Recursive: true, Cursor: after})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Entries {
			if e.Kind != api.File {
				continue
			}
			_, data, err := api.ReadFile(context.Background(), d, e.ID, e.Rev, 64<<20)
			if err != nil {
				t.Fatal(e.Path, err)
			}
			files[e.Path] = api.HashBlock(data)
		}
		if after = page.Cursor; after == "" {
			return files
		}
	}
}

func same(t *testing.T, drives ...drive) map[string]string {
	t.Helper()
	var first map[string]string
	eventually(t, "all have the same files", func() bool {
		first = drives[0].tree(t)
		for _, d := range drives[1:] {
			if other := d.tree(t); fmt.Sprint(other) != fmt.Sprint(first) {
				return false
			}
		}
		return true
	})
	return first
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(time.Minute); !ok(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never:", what)
		}
	}
}

func noise(seed uint64, n int) []byte {
	r, data := rand.New(rand.NewPCG(seed, 1)), make([]byte, n)
	for i := range data {
		data[i] = byte(r.Uint32())
	}
	return data
}

const poem = "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\n"

func TestTwoComputers(t *testing.T) {
	s := newStorage(t)
	a, b := newComputer(t, "anna"), newComputer(t, "ben")
	small, middle, large := []byte("hello\n"), noise(1, 100<<10), noise(2, 9<<20)

	a.ok("up")
	on := a.drive()
	on.put(t, "small.txt", 0, small)
	on.put(t, "in/middle.bin", 0, middle)
	on.put(t, "in/large.bin", 0, large)
	on.put(t, "poem.txt", 0, []byte(poem))

	wrong := "sb_secret_wrong\n"
	if s.id != "" {
		wrong = s.id + "\n" + wrong
	}
	bad := a.run(wrong, "cloud", "connect", "--key-stdin", s.url)
	if bad.status == 0 || !strings.Contains(bad.err, "Nothing was changed") || strings.Contains(bad.err+bad.out, "sb_secret_wrong") {
		t.Fatalf("a wrong key: %+v", bad)
	}
	a.connect(s)
	b.connect(s)
	on, there := a.drive(), b.drive()
	there.shows(t, "small.txt", small)
	there.shows(t, "in/middle.bin", middle)
	there.shows(t, "in/large.bin", large)

	// Changes go both ways, large ones too.
	more := noise(3, 5<<20)
	there.put(t, "from-ben.bin", 0, more)
	on.shows(t, "from-ben.bin", more)
	on.put(t, "from-anna.txt", 0, []byte("anna\n"))
	there.shows(t, "from-anna.txt", []byte("anna\n"))

	// Both change one text from the same version, in different lines.
	base := there.shows(t, "poem.txt", []byte(poem)).Rev
	on.put(t, "poem.txt", base, []byte(strings.Replace(poem, "two", "TWO", 1)))
	there.put(t, "poem.txt", base, []byte(strings.Replace(poem, "eight", "EIGHT", 1)))
	merged := []byte(strings.NewReplacer("two", "TWO", "eight", "EIGHT").Replace(poem))
	base = on.shows(t, "poem.txt", merged).Rev
	there.shows(t, "poem.txt", merged)

	// Then the same line: nothing is lost, and both see both.
	on.put(t, "poem.txt", base, bytes.Replace(merged, []byte("five"), []byte("anna"), 1))
	there.put(t, "poem.txt", base, bytes.Replace(merged, []byte("five"), []byte("ben"), 1))
	files := same(t, on, there)
	poems := 0
	for path := range files {
		if strings.HasPrefix(path, "poem") {
			poems++
		}
	}
	if poems != 2 {
		t.Fatalf("no conflict copy: %v", files)
	}

	// Ben takes back what Anna did.
	did := on.put(t, "small.txt", on.shows(t, "small.txt", small).Rev, []byte("a mistake\n"))
	there.shows(t, "small.txt", []byte("a mistake\n"))
	b.ok("undo", strconv.FormatInt(did.Seq, 10), "--yes")
	on.shows(t, "small.txt", small)

	// Anna's computer is off. Ben goes on, and can read what only Anna had opened.
	on.put(t, "last.bin", 0, middle[:90<<10])
	a.ok("down")
	there.shows(t, "last.bin", middle[:90<<10])
	there.put(t, "alone.bin", 0, noise(4, 200<<10))
	a.ok("up")
	on = a.drive()
	on.shows(t, "alone.bin", noise(4, 200<<10))

	// Ben loses his data folder.
	want := same(t, on, there)
	b.ok("down")
	if err := os.RemoveAll(b.data()); err != nil {
		t.Fatal(err)
	}
	b.connect(s)
	there = b.drive()
	if got := there.tree(t); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("after connecting again: %v, not %v", got, want)
	}

	// Anna leaves with everything, also what she never opened.
	there.put(t, "never-opened.bin", 0, noise(5, 5<<20))
	on.wait(t, "never-opened.bin")
	a.ok("cloud", "disconnect")
	s.set(func() { s.down = true })
	on = a.drive()
	on.shows(t, "never-opened.bin", noise(5, 5<<20))
	on.tree(t)
	if a.cloud().Connected {
		t.Error("still connected")
	}
	s.set(func() { s.down = false })
	on.put(t, "only-anna.txt", 0, small)
	there.put(t, "only-ben.txt", 0, small)
	time.Sleep(3 * time.Second)
	if _, _, err := there.read("only-anna.txt"); api.CodeOf(err) != api.CodeNotFound {
		t.Error("a change after leaving arrived:", err)
	}
	if _, _, err := on.read("only-ben.txt"); api.CodeOf(err) != api.CodeNotFound {
		t.Error("a change arrived after leaving:", err)
	}
}

func (d drive) wait(t *testing.T, path string) {
	t.Helper()
	eventually(t, path+" is listed", func() bool {
		_, err := d.Stat(context.Background(), path)
		return err == nil
	})
}

func TestStorageAway(t *testing.T) {
	s := newStorage(t)
	a, b := newComputer(t, "anna"), newComputer(t, "ben")
	a.connect(s)
	b.connect(s)
	on, there := a.drive(), b.drive()
	on.put(t, "before.txt", 0, []byte("before\n"))
	there.shows(t, "before.txt", []byte("before\n"))

	s.set(func() { s.down = true })
	on.shows(t, "before.txt", []byte("before\n")) // reading goes on
	failed := make(chan error, 1)
	go func() {
		_, err := on.save("while.txt", 0, []byte("while\n"))
		failed <- err
	}()
	eventually(t, "status says offline", func() bool { return a.cloud().Problem == "offline" })
	time.Sleep(2 * time.Second)
	s.set(func() { s.down = false })
	if err := <-failed; err != nil {
		// It was refused, so it must be possible to save it now.
		on.put(t, "while.txt", 0, []byte("while\n"))
	}
	there.shows(t, "while.txt", []byte("while\n"))
	there.put(t, "after.txt", 0, []byte("after\n"))
	on.shows(t, "after.txt", []byte("after\n"))
	same(t, on, there)
	eventually(t, "status is fine again", func() bool { return a.cloud().Problem == "" })

	if s.id != "" {
		return // this test cannot replace the key of a real bucket
	}
	// The key is replaced in the project.
	s.set(func() { s.key = "sb_secret_the_next" })
	eventually(t, "status asks for a key", func() bool { return b.cloud().Problem == "key" })
	if _, err := there.save("refused.txt", 0, nil); err == nil {
		t.Error("saved without a key")
	}
	b.connect(s)
	a.connect(s)
	on, there = a.drive(), b.drive()
	there.put(t, "again.txt", 0, []byte("again\n"))
	on.shows(t, "again.txt", []byte("again\n"))
}

// The connection dies without a word, as after sleep. Each save gets an answer
// before a mounted folder gives up, and the server stops at once.
func TestStorageFrozen(t *testing.T) {
	s := newStorage(t)
	a, b := newComputer(t, "anna"), newComputer(t, "ben")
	a.connect(s)
	b.connect(s)
	on, there := a.drive(), b.drive()
	on.put(t, "before.txt", 0, []byte("before\n"))
	there.shows(t, "before.txt", []byte("before\n"))

	thaw := make(chan struct{})
	s.set(func() { s.frozen = thaw })
	req := api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "while.txt", Content: &api.Content{Size: 6, Inline: []byte("while\n")}, OnConflict: api.Copy}}}
	start := time.Now()
	if _, err := on.Commit(context.Background(), req); api.CodeOf(err) != api.CodeUnavailable {
		t.Error("saved without the storage:", err)
	}
	t.Log("the answer took", time.Since(start))
	if took := time.Since(start); took > 40*time.Second {
		t.Error("it took too long")
	}
	on.shows(t, "before.txt", []byte("before\n"))

	failed := make(chan error, 1)
	go func() {
		_, err := on.save("later.txt", 0, []byte("later\n"))
		failed <- err
	}()
	time.Sleep(time.Second)
	start = time.Now()
	a.ok("down")
	t.Log("to stop took", time.Since(start))
	if took := time.Since(start); took > 7*time.Second {
		t.Error("it took too long")
	}
	if err := <-failed; err == nil {
		t.Error("saved without the storage")
	}
	s.set(func() { s.frozen = nil })
	close(thaw)
	a.ok("up")
	on = a.drive()
	first, err := on.Commit(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := on.Commit(context.Background(), req); err != nil || again.Seq != first.Seq {
		t.Fatal("it was saved twice:", again, err)
	}
	there.shows(t, "while.txt", []byte("while\n"))
	same(t, on, there)
}

// Three computers write at once while two of them are killed over and over. All
// that was answered is there in the end, once, on every one.
func TestKilledWhileWriting(t *testing.T) {
	s := newStorage(t)
	var all []*computer
	for _, name := range []string{"anna", "ben", "cleo"} {
		c := newComputer(t, name)
		c.connect(s)
		all = append(all, c)
	}
	body := func(path string) []byte {
		if strings.HasSuffix(path, "7") {
			return bytes.Repeat([]byte(path+"\n"), 8000)
		}
		return []byte(path + "\n")
	}
	ctx, stop := context.WithTimeout(context.Background(), *writing)
	defer stop()
	var mu sync.Mutex
	acked := map[string]bool{}
	var running sync.WaitGroup
	for i, c := range all {
		for w := range 2 {
			running.Go(func() {
				for n := 0; ctx.Err() == nil; n++ {
					d := c.drive()
					if d.Drive == nil {
						time.Sleep(100 * time.Millisecond)
						continue
					}
					path := fmt.Sprintf("%s-%d/f%d", c.name, w, n)
					if _, err := d.save(path, 0, body(path)); err == nil {
						mu.Lock()
						acked[path] = true
						mu.Unlock()
					}
				}
			})
		}
		if i > 0 {
			running.Go(func() {
				for ctx.Err() == nil {
					time.Sleep(time.Second + rand.N(2*time.Second))
					c.kill()
					c.restart()
				}
			})
		}
	}
	running.Wait()
	var drives []drive
	for _, c := range all {
		drives = append(drives, c.drive())
	}
	files := same(t, drives...)
	t.Logf("%d saves answered, %d files", len(acked), len(files))
	if len(acked) < 20 {
		t.Error("hardly anything was written")
	}
	for path := range acked {
		if files[path] != api.HashBlock(body(path)) {
			t.Errorf("%s was answered and is %q", path, files[path])
		}
	}
	for path := range files {
		if strings.Contains(path, "conflict") {
			t.Error("a save was made twice:", path)
		}
	}
}

// The first connect stops while the large files go up, and goes on later
// without sending them all again.
func TestFirstConnectStopped(t *testing.T) {
	s := newStorage(t)
	a, b := newComputer(t, "anna"), newComputer(t, "ben")
	a.ok("up")
	on := a.drive()
	var bodies [][]byte
	for i := range 8 {
		bodies = append(bodies, noise(uint64(i), 3<<20))
		on.put(t, fmt.Sprintf("film%d.bin", i), 0, bodies[i])
	}
	var blocks int
	s.set(func() {
		s.hook = func(what, name string) {
			if strings.HasPrefix(name, "blocks/") {
				s.mu.Lock()
				defer s.mu.Unlock()
				if blocks++; blocks > 5 {
					s.down = true
				}
			}
		}
	})
	if r := a.run(s.typed(), "cloud", "connect", "--key-stdin", s.url); r.status == 0 {
		t.Fatalf("connected without storage: %+v", r)
	}
	sent := s.names("blocks/")
	if len(sent) == 0 {
		t.Fatal("nothing arrived before the storage went away")
	}
	s.set(func() { s.down, s.hook = false, nil })
	// Until the first round there is nothing to join, and Anna can go on.
	if r := a.run("", "status"); r.status != 0 {
		t.Logf("status: %+v", r)
	}
	a.ok("up")
	a.drive().shows(t, "film0.bin", bodies[0])
	a.connect(s)
	times := map[string]int{}
	for _, name := range s.names("blocks/") {
		hash, _, _ := strings.Cut(name, ".")
		times[hash]++
	}
	for _, name := range sent {
		if hash, _, _ := strings.Cut(name, "."); times[hash] != 1 {
			t.Errorf("%s is there %d times", hash, times[hash])
		}
	}
	b.connect(s)
	for i, data := range bodies {
		b.drive().shows(t, fmt.Sprintf("film%d.bin", i), data)
	}
}
