package store

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/sharedlog"
)

// A folder whose large files are in a bucket of its own can be shared too.
func TestSharedFromABucket(t *testing.T) {
	t.Parallel()
	dir, opt := t.TempDir(), fakeBucket(t)
	opt.Log = quiet()
	s, err := Open(dir, opt)
	check(t, err)
	made, err := s.Setup(bg, "Ada", "laptop")
	check(t, err)
	info, err := s.signedIn(t, made.Secret).CreateDrive(bg, "Work")
	check(t, err)
	d, err := s.signedIn(t, made.Secret).Open(bg, info.ID)
	check(t, err)
	big := noise(300 << 10)
	e := save(t, d, "big.bin", 0, send(t, d, big))
	check(t, s.Close())

	b := newBucket()
	s, err = Open(dir, Options{Shared: b.line(), Log: quiet(), Getenv: opt.Getenv})
	check(t, err)
	other, _ := joins(t, b)
	for _, s := range []*Store{s, other} {
		d, err := s.signedIn(t, made.Secret).Open(bg, info.ID)
		check(t, err)
		reads(t, d, e.ID, 0, big)
	}
	check(t, s.Close())
	// It does not need the old bucket or its keys any more.
	s, err = Open(dir, Options{Shared: b.line(), Log: quiet()})
	check(t, err)
	check(t, s.Close())
}

// Large files that were sent before a stop are not sent again.
func TestSharedSendingGoesOn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, a, d := owned(t, dir, nil)
	var files []api.Entry
	for i := range 12 {
		files = append(files, save(t, d, fmt.Sprint(i), 0, send(t, d, noise(100<<10))))
	}
	info, err := d.Info(bg)
	check(t, err)
	check(t, s.Close())

	h := newHooked()
	b := newBucket()
	b.objects = h.Memory
	puts := 0
	h.always(&h.before, func(call, name string) error {
		if call != "put" {
			return nil
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if puts++; puts > 5 {
			return errCable
		}
		return nil
	})
	if _, err := openEnd(dir, b.line(), nil); !errors.Is(err, errCable) || !strings.Contains(err.Error(), "of 12 parts") {
		t.Fatal(err)
	}
	if n := len(h.names(t)); n == 0 || b.len() != 0 {
		t.Fatal(n, "blocks arrived, and rounds:", b.len())
	}
	sent := h.names(t)
	// One of them is lost meanwhile, and is noticed.
	check(t, h.Delete(bg, sent[0]))
	h.mu.Lock()
	puts = -100
	h.mu.Unlock()
	s, err = openEnd(dir, b.line(), nil)
	check(t, err)
	defer s.Close()
	if n := len(h.names(t)); n != 12 {
		t.Fatal("there are", n, "blocks for 12 files")
	}
	if again := puts + 100; again != 12-len(sent)+1 {
		t.Fatal(again, "were sent again, and there were", len(sent))
	}
	other, _ := joins(t, b)
	d, err = (&Account{s: other, token: a.token}).Open(bg, info.ID)
	check(t, err)
	for _, e := range files {
		if _, err := other.Verify(bg, true); err != nil {
			t.Fatal(err)
		}
		if _, _, err := api.ReadFile(bg, d, e.ID, 0, 1<<20); err != nil {
			t.Fatal(err)
		}
	}
}

// A computer whose clock is far ahead does not remove for good what another
// one deleted a moment ago. One that is right does so in time.
func TestSharedFastClockPurgesNothing(t *testing.T) {
	t.Parallel()
	b := newBucket()
	right, fast := &clock{at: time.Now()}, &clock{at: time.Now().Add(90 * day)}
	enter := func(c *clock) *Store {
		s, err := Open(t.TempDir(), Options{Shared: b.line(), Log: quiet(), Now: c.now})
		check(t, err)
		t.Cleanup(func() { s.Close() })
		return s
	}
	one := enter(right)
	made, err := one.Setup(bg, "Ada", "laptop")
	check(t, err)
	a := one.signedIn(t, made.Secret)
	info, err := a.CreateDrive(bg, "Work")
	check(t, err)
	check(t, a.DeleteDrive(bg, info.ID))
	two := enter(fast)
	tidy := func(s *Store) int {
		t.Helper()
		check(t, s.Refresh(bg))
		_, err := s.Clean(bg)
		check(t, err)
		return count2(t, s, "drives")
	}
	for range 5 {
		if tidy(two) != 1 {
			t.Fatal("a fast clock removed a drive")
		}
	}
	for range 29 {
		right.add(day)
		fast.add(day)
		if tidy(two) != 1 || tidy(one) != 1 {
			t.Fatal("it went early")
		}
	}
	right.add(2 * day)
	if tidy(one) != 0 {
		t.Fatal("it is still there after its time")
	}
}

// The answer to a change stays for its time, also when the clock of the computer
// that made it was slow then.
func TestSharedSlowClockForgetsNoAnswer(t *testing.T) {
	t.Parallel()
	b := newBucket()
	right, slow := &clock{at: time.Now()}, &clock{at: time.Now().Add(-keyLife - day)}
	enter := func(c *clock) *Store {
		s, err := Open(t.TempDir(), Options{Shared: b.line(), Log: quiet(), Now: c.now})
		check(t, err)
		t.Cleanup(func() { s.Close() })
		return s
	}
	one, two := enter(right), enter(slow)
	made, err := one.Setup(bg, "Ada", "laptop")
	check(t, err)
	info, err := one.signedIn(t, made.Secret).CreateDrive(bg, "Work")
	check(t, err)
	check(t, two.Refresh(bg))
	d, err := two.signedIn(t, made.Secret).Open(bg, info.ID)
	check(t, err)
	req := api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "a.txt", OnConflict: api.Copy, Content: send(t, d, []byte("a"))}}}
	first, err := d.Commit(bg, req)
	check(t, err)
	e := first.Results[0].Entry
	slow.add(keyLife + day) // somebody sets it
	_, err = d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpDelete, ID: e.ID, Base: e.Rev}}})
	check(t, err)
	for range 3 {
		check(t, one.Refresh(bg))
		_, err = one.Clean(bg)
		check(t, err)
	}
	check(t, two.Refresh(bg))
	if again, err := d.Commit(bg, req); err != nil || again.Seq != first.Seq {
		t.Fatalf("the change was made at %d and again at %d: %v", first.Seq, again.Seq, err)
	}
}

// A save that has to read a large file from the storage first does not make
// the other saves on this computer wait for it.
func TestSharedFarBlocksHoldNobodyUp(t *testing.T) {
	t.Parallel()
	c := newComputers(t)
	var text strings.Builder
	for i := range 9000 {
		fmt.Fprintf(&text, "line %d of the book\n", i)
	}
	base := text.String()
	e := mustPut(t, c.d[0], "book.txt", 0, []byte(base))
	theirs := strings.Replace(base, "line 10 ", "LINE 10 ", 1)
	mustPut(t, c.d[0], "book.txt", e.Rev, []byte(theirs))
	c.meet(t)
	mine := strings.Replace(base, "line 8000 ", "LINE 8000 ", 1)
	content := send(t, c.d[1], []byte(mine))

	asked, answer := make(chan struct{}, 10), make(chan struct{})
	c.b.always(&c.b.before, func(call, name string) error {
		if call == "get" {
			asked <- struct{}{}
			<-answer
		}
		return nil
	})
	merged := make(chan error, 1)
	go func() {
		_, err := c.d[1].Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "book.txt", Base: e.Rev, Content: content, OnConflict: api.Merge}}})
		merged <- err
	}()
	select {
	case <-asked:
	case err := <-merged:
		t.Fatal("it was saved without reading the file:", err)
	case <-time.After(20 * time.Second):
		t.Fatal("it did not read the file")
	}
	saved := make(chan error, 1)
	go func() {
		_, err := c.d[1].Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMkdir, Path: "quick"}}})
		saved <- err
	}()
	select {
	case err := <-saved:
		check(t, err)
	case <-time.After(20 * time.Second):
		t.Error("another save waited for the download")
	}
	close(answer)
	check(t, <-merged)
	c.meet(t)
	_, got, err := api.ReadFile(bg, c.d[0], e.ID, 0, 1<<20)
	if want := strings.Replace(theirs, "line 8000 ", "LINE 8000 ", 1); err != nil || !bytes.Equal(got, []byte(want)) {
		t.Fatal("the two changes were not merged:", err)
	}
}

// The log says that a snapshot is damaged and then offers an older one.
func TestSharedDamagedSnapshot(t *testing.T) {
	t.Parallel()
	g := newTeam(t, 1)
	e := g.b.line()
	tries := 0
	e.hook(func(call string, _ int64) error {
		if call == "restore" {
			if tries++; tries == 1 {
				return fmt.Errorf("part 3: %w", sharedlog.ErrDamaged)
			}
		}
		return nil
	}, nil)
	s, err := openEnd(t.TempDir(), e, nil)
	check(t, err)
	defer s.Close()
	if tries != 2 {
		t.Fatal("tried", tries, "times")
	}
	equalAll(t, g.stores[0], s)
}

// The Bonito from before the shared mode knew seven migrations, and refuses a
// database with more. So shared data has more from its first round on.
func TestSharedIsNewerThanOldBonito(t *testing.T) {
	t.Parallel()
	b := newBucket()
	dir := t.TempDir()
	s, _, _ := owned(t, dir, nil)
	check(t, s.Close())
	s, err := openEnd(dir, b.line(), nil)
	check(t, err)
	defer s.Close()
	other, _ := joins(t, b)
	for i, schema := range []int{b.rounds[1].Schema, b.snap.Schema, pragma(t, s, "user_version"), pragma(t, other, "user_version")} {
		if schema <= 7 {
			t.Fatal(i, "has version", schema)
		}
	}
}
