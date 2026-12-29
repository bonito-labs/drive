package store

import (
	"crypto/rand"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// TestScale fills a drive with BONITO_SCALE files and says how long everything
// takes that touches all of them. Files hold BONITO_SCALE_BYTES bytes, or 200.
// BONITO_SCALE_DIR keeps the full folder, and a later run starts from it.
func TestScale(t *testing.T) {
	files, _ := strconv.Atoi(os.Getenv("BONITO_SCALE"))
	if files == 0 {
		t.Skip("set BONITO_SCALE to a number of files")
	}
	size, _ := strconv.Atoi(os.Getenv("BONITO_SCALE_BYTES"))
	size = max(size, 200)
	dir, keep := t.TempDir(), os.Getenv("BONITO_SCALE_DIR")
	secret, _ := os.ReadFile(filepath.Join(keep, "secret"))
	var s *Store
	var a *Account
	var d api.Drive
	var err error
	if len(secret) > 0 {
		dir = keep
		s = open(t, dir)
		a, err = s.Account(string(secret), "")
		must(t, err)
		d, err = a.Open(bg, "Work")
		must(t, err)
	} else {
		if keep != "" {
			dir = keep
		}
		s, a, d = owned(t, dir, time.Now)
	}
	info, err := d.Info(bg)
	must(t, err)
	timed := func(what string, f func()) {
		t.Helper()
		start := time.Now()
		f()
		t.Logf("%-34s %8.3f s", what, time.Since(start).Seconds())
	}
	number := 0
	if len(secret) > 0 { // an earlier run left some
		number = files + int(time.Now().Unix()%1e6)*1000
	}
	commit := func(n int) time.Duration {
		req := api.CommitRequest{Key: api.NewKey()}
		noise := make([]byte, n*size)
		rand.Read(noise)
		for i := range n {
			data := noise[i*size : (i+1)*size]
			copy(data, "a line of text\n")
			req.Ops = append(req.Ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("area %d/part %d/note %d.md", number/100000, number/1000%100, number%1000),
				Content: &api.Content{Size: int64(size), Inline: data}})
			number++
		}
		start := time.Now()
		if _, err := d.Commit(bg, req); err != nil {
			t.Fatal(err)
		}
		return time.Since(start)
	}
	var took []time.Duration
	began := time.Now()
	for number < files {
		took = append(took, commit(1000))
		if number%500_000 == 0 || number == files {
			t.Logf("%8d files after %5.0f s, database %s", number, time.Since(began).Seconds(), Size(dirSize(t, dir)))
		}
	}
	if len(secret) > 0 {
		for range 100 {
			took = append(took, commit(1000))
		}
	} else if keep != "" {
		me, err := a.Me(bg)
		must(t, err)
		made, err := s.Issue(bg, me.User.ID, api.TokenRequest{Label: "later", Kind: api.DeviceToken})
		must(t, err)
		must(t, os.WriteFile(filepath.Join(keep, "secret"), []byte(made.Secret), 0o600))
	}
	last := took[len(took)*9/10:]
	slices.Sort(last)
	t.Logf("commits of 1,000 at the end: p50 %s, p95 %s, worst %s", last[len(last)/2], last[len(last)*95/100], last[len(last)-1])
	took = nil
	for range 200 {
		took = append(took, commit(1))
	}
	slices.Sort(took)
	t.Logf("commits of 1 at the end: p50 %s, p95 %s", took[100], took[190])

	list := func(d api.Drive, opt api.ListOptions) int {
		n := 0
		for {
			page, err := d.List(bg, opt)
			must(t, err)
			n += len(page.Entries)
			if opt.Cursor = page.Cursor; opt.Cursor == "" {
				return n
			}
		}
	}
	timed("list the top", func() { list(d, api.ListOptions{}) })
	timed("list a folder of 1,000", func() { list(d, api.ListOptions{Folder: "area 0/part 7"}) })
	timed("list everything", func() {
		if n := list(d, api.ListOptions{Recursive: true}); n < files {
			t.Errorf("listed %d", n)
		}
	})
	timed("stop", func() { must(t, s.Close()) })
	timed("start", func() { s = open(t, dir) })
	defer func() { s.Close() }()
	a = &Account{s: s, token: a.token}
	d, err = a.Open(bg, info.ID)
	must(t, err)
	timed("first save after it", func() {
		_, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "needle.md", Content: &api.Content{Size: 8, Inline: []byte("needle x")}}}})
		must(t, err)
	})
	grep := func() {
		opt := api.GrepOptions{Pattern: "needle x"}
		for {
			page, err := d.Grep(bg, opt)
			must(t, err)
			if len(page.Matches) > 0 {
				return
			}
			if opt.Cursor = page.Cursor; opt.Cursor == "" {
				t.Fatal("not found")
			}
		}
	}
	if os.Getenv("BONITO_SCALE_GREP") != "" {
		timed("first search", grep)
		timed("second search", grep)
	}
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	t.Logf("Go heap %s", Size(int64(m.HeapAlloc)))
	timed("clean up", func() { _, err := s.Clean(bg); must(t, err) })
	during := make(chan struct{})
	go func() {
		defer close(during)
		timed("check", func() {
			c, err := s.Verify(bg, false)
			must(t, err)
			if len(c.Problems) > 0 {
				t.Error(c.Problems)
			}
		})
	}()
	var worst time.Duration
	for done := false; !done; {
		select {
		case <-during:
			done = true
		case <-time.After(100 * time.Millisecond):
			worst = max(worst, commit(1))
		}
	}
	t.Logf("slowest save during the check %s", worst)
	timed("backup", func() { _, err := s.Backup(bg, filepath.Join(t.TempDir(), "backup"), false); must(t, err) })
	timed("delete a folder of 100,000", func() {
		info, err := d.Info(bg)
		must(t, err)
		_, err = d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Deletes: api.GuardMeant, Ops: []api.Op{{Kind: api.OpDelete, Path: "area 0", Base: info.Seq}}})
		must(t, err)
	})
	if keep != "" {
		return
	}
	must(t, a.DeleteDrive(bg, info.ID))
	timed("purge", func() { _, _, err := s.Purge(bg, info.ID); must(t, err) })
	timed("clean up after the purge", func() { _, err := s.Clean(bg); must(t, err) })
	t.Logf("database then %s", Size(dirSize(t, dir)))
}

func dirSize(t *testing.T, dir string) (total int64) {
	must(t, filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		info, err := e.Info()
		if err == nil {
			total += info.Size()
		}
		return nil
	}))
	return total
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
