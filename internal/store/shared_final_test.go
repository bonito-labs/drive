package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/remote"
	"github.com/bonito-labs/drive/internal/sharedlog"
)

// frozenLine is a computer whose connection dies without a word when a round is
// sent, before it arrives or after. Questions get no answer either.
type frozenLine struct {
	*line
	on, lands bool
}

func (f *frozenLine) Append(ctx context.Context, r sharedlog.Round) error {
	if !f.on {
		return f.line.Append(ctx, r)
	}
	if f.lands {
		if err := f.line.Append(ctx, r); err != nil && !errors.Is(err, sharedlog.ErrTaken) {
			return err
		}
	}
	f.hook(func(string, int64) error { return remote.ErrUnavailable }, nil)
	<-ctx.Done()
	return fmt.Errorf("%w: %w", sharedlog.ErrUnknown, ctx.Err())
}

// A write answers although the storage never does, and what became of it is
// found out later.
func TestSharedStorageHangs(t *testing.T) {
	old := appendFor
	defer func() { appendFor = old }()
	appendFor = 200 * time.Millisecond
	for _, lands := range []bool{false, true} {
		t.Run(fmt.Sprint("lands=", lands), func(t *testing.T) {
			g := newTeam(t, 1)
			way := &frozenLine{line: g.b.line(), lands: lands}
			s, err := Open(t.TempDir(), Options{Shared: way, Log: quiet()})
			check(t, err)
			defer func() { s.Close() }()
			d := g.on(t, s, 0)
			req := api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{put("a.txt", send(t, d, []byte("hello")))}}
			check(t, s.call(bg, func() error { way.on = true; return nil }))
			start := time.Now()
			if _, err := d.Commit(bg, req); api.CodeOf(err) != api.CodeUnavailable {
				t.Fatal(err)
			}
			if took := time.Since(start); took > 10*time.Second {
				t.Fatal("the answer took", took)
			}
			if !s.Shared().Unknown {
				t.Fatal("it does not say that it does not know")
			}
			check(t, s.call(bg, func() error { way.on = false; return nil }))
			way.hook(nil, nil)
			first, err := d.Commit(bg, req)
			check(t, err)
			if again, err := d.Commit(bg, req); err != nil || again.Seq != first.Seq {
				t.Fatal("a retry was a second commit:", again, err)
			}
			equalAll(t, s, g.stores[0])
		})
	}
}

// Closing gives up a round whose storage does not answer. The next start finds
// out whether it arrived.
func TestSharedClosesWhileStorageHangs(t *testing.T) {
	t.Parallel()
	for _, lands := range []bool{false, true} {
		t.Run(fmt.Sprint("lands=", lands), func(t *testing.T) {
			g := newTeam(t, 1)
			way := &frozenLine{line: g.b.line(), lands: lands}
			s, err := Open(t.TempDir(), Options{Shared: way, Log: quiet()})
			check(t, err)
			d := g.on(t, s, 0)
			req := api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{put("a.txt", send(t, d, []byte("hello")))}}
			check(t, s.call(bg, func() error { way.on = true; return nil }))
			var answers [3]chan error
			for i := range answers {
				answers[i] = make(chan error, 1)
				r := req
				if i > 0 {
					r = api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMkdir, Path: fmt.Sprint(i)}}}
				}
				go func() { _, err := d.Commit(bg, r); answers[i] <- err }()
				time.Sleep(50 * time.Millisecond)
			}
			start := time.Now()
			check(t, s.Close())
			if took := time.Since(start); took > 5*time.Second {
				t.Fatal("closing took", took)
			}
			for _, answer := range answers {
				if err := <-answer; api.CodeOf(err) != api.CodeUnavailable {
					t.Fatal(err)
				}
			}
			s, err = openEnd(s.dir, g.b.line(), nil)
			check(t, err)
			defer s.Close()
			d = g.on(t, s, 0)
			first, err := d.Commit(bg, req)
			check(t, err)
			if again, err := d.Commit(bg, req); err != nil || again.Seq != first.Seq {
				t.Fatal("a retry was a second commit:", again, err)
			}
			equalAll(t, s, g.stores[0])
		})
	}
}

// roundLimit takes no round above a size.
type roundLimit struct {
	*line
	most int64
}

func (l *roundLimit) Append(ctx context.Context, r sharedlog.Round) error {
	if sizeOf(r) > l.most {
		return sharedlog.ErrTooLarge
	}
	return l.line.Append(ctx, r)
}

// A write that is too large is refused for good, and those that ran in the same
// batch go through.
func TestSharedWriteTooLarge(t *testing.T) {
	t.Parallel()
	g := newTeam(t, 1)
	s, err := Open(t.TempDir(), Options{Shared: &roundLimit{g.b.line(), 1 << 20}, Log: quiet()})
	check(t, err)
	defer s.Close()
	small, large := make(chan error, 5), make(chan error, 1)
	check(t, s.call(bg, func() error { // so that they wait together
		for i := range cap(small) {
			go func() {
				small <- s.write(bg, func(x *txn) error {
					return x.exec(`INSERT INTO meta (key, value) VALUES (?, 1)`, fmt.Sprint("small ", i))
				})
			}()
		}
		go func() {
			large <- s.write(bg, func(x *txn) error {
				return x.exec(`INSERT INTO meta (key, value) VALUES ('large', randomblob(2000000))`)
			})
		}()
		time.Sleep(100 * time.Millisecond)
		return nil
	}))
	for range cap(small) {
		check(t, <-small)
	}
	if err := <-large; api.CodeOf(err) != api.CodeInvalid {
		t.Fatal(err)
	}
	if now := s.Shared(); now.Offline || now.Unknown || now.Problem != "" {
		t.Fatalf("%+v", now)
	}
	if n := count2(t, s, "meta WHERE key LIKE 'small %'"); n != cap(small) {
		t.Fatal(n)
	}
	equalAll(t, s, g.stores[0])
}

// A snapshot can say that it is larger than the disk.
func TestSharedSnapshotNeedsRoom(t *testing.T) {
	t.Parallel()
	g := newTeam(t, 2)
	check(t, g.stores[1].Refresh(bg))
	g.ends[1].hook(func(string, int64) error { return errCable }, nil)
	save(t, g.drives[0], "a.txt", 0, send(t, g.drives[0], []byte("hello")))
	g.stores[0].sh.saving.Lock()
	err := g.stores[0].snapshot(bg)
	g.stores[0].sh.saving.Unlock()
	check(t, err)
	g.b.forget()
	g.b.mu.Lock()
	pages := g.b.snap.Pages
	g.b.snap.Pages = 1<<32 - 1
	g.b.mu.Unlock()
	g.ends[1].hook(nil, nil)
	if err := g.stores[1].Refresh(bg); api.CodeOf(err) != api.CodeFull {
		t.Fatal(err)
	}
	if _, err := openEnd(t.TempDir(), g.b.line(), nil); api.CodeOf(err) != api.CodeFull {
		t.Fatal(err)
	}
	// What it has can still be read.
	check(t, g.stores[1].Close())
	again, err := openEnd(g.stores[1].dir, g.b.line(), nil)
	check(t, err)
	defer again.Close()
	g.stores[1] = again
	g.b.mu.Lock()
	g.b.snap.Pages = pages
	g.b.mu.Unlock()
	check(t, g.stores[1].Refresh(bg))
	equalAll(t, g.stores...)
}

// Bonito is updated while the storage is away. The files can be read, the
// database stays as the log has it, and the update ends once the storage is back.
func TestSharedUpgradeOffline(t *testing.T) {
	now := migrations
	forget := func() { schemas.Delete(len(now) + 1) } // another test has other tables in that version
	forget()
	defer func() { migrations = now; forget() }()
	for _, first := range []string{"itself", "write", "other"} {
		t.Run(first, func(t *testing.T) {
			migrations = now
			g := newTeam(t, 2)
			e := g.b.line()
			s, err := openEnd(t.TempDir(), e, nil)
			check(t, err)
			save(t, g.drives[0], "a.txt", 0, send(t, g.drives[0], []byte("hello")))
			large := noise(100 << 10)
			save(t, g.drives[0], "large.bin", 0, send(t, g.drives[0], large))
			check(t, s.Refresh(bg))
			check(t, s.Close())
			for _, other := range g.stores {
				check(t, other.Close())
			}
			// The new version cannot read the old tables.
			migrations = append(slices.Clone(now), `ALTER TABLE users RENAME COLUMN name TO name2; ALTER TABLE users RENAME COLUMN name2 TO name; ALTER TABLE drives ADD COLUMN extra TEXT NOT NULL DEFAULT 'new'`)
			e.hook(func(string, int64) error { return errCable }, nil)
			s, err = openEnd(s.dir, e, nil)
			check(t, err)
			defer func() { s.Close() }()
			// And once more, as the computer is restarted.
			check(t, s.Close())
			s, err = openEnd(s.dir, e, nil)
			check(t, err)
			extra := func() (text string) {
				check(t, s.read(bg, func(q *conn) error {
					_, err := q.get(`SELECT extra FROM drives`, nil, &text)
					return err
				}))
				return text
			}
			if extra() != "new" || !s.Shared().Upgrade || !s.Shared().Offline {
				t.Fatalf("%+v", s.Shared())
			}
			d := g.on(t, s, 0)
			if got := textOf(t, d, "a.txt"); got != "hello" {
				t.Fatal(got)
			}
			if got, err := d.Stat(bg, "large.bin"); err != nil || got.Size != int64(len(large)) {
				t.Fatal(got, err)
			}
			if _, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMkdir, Path: "x"}}}); api.CodeOf(err) != api.CodeUnavailable {
				t.Fatal(err)
			}
			var version int
			check(t, s.call(bg, func() error {
				_, err := s.sh.look.get(`PRAGMA user_version`, nil, &version)
				return err
			}))
			if version != len(now) {
				t.Fatal("the database got tables that the log does not have:", version)
			}
			info, err := d.Info(bg)
			check(t, err)
			_, changed, _ := s.hub.follow(d.(*Drive).n)

			if first == "other" {
				up, err := openEnd(g.stores[0].dir, g.b.line(), nil)
				check(t, err)
				defer up.Close()
				save(t, g.on(t, up, 0), "b.txt", 0, send(t, g.on(t, up, 0), []byte("there")))
			}
			rounds := g.b.len()
			_, release := holdReaders(t, s, readerCount) // each of them reads the copy
			release()
			// Someone reads during the switch, and nobody reads later.
			reading, enough, read := make(chan bool), make(chan bool), make(chan error, 1)
			go func() {
				read <- s.read(bg, func(*conn) error { close(reading); <-enough; return nil })
			}()
			<-reading
			e.hook(nil, nil)
			if first == "write" {
				save(t, d, "b.txt", 0, send(t, d, []byte("there")))
				if got := textOf(t, d, "b.txt"); got != "there" {
					t.Fatal("the writer does not see what it wrote:", got)
				}
			}
			for end := time.Now().Add(20 * time.Second); s.Shared().Upgrade; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the update never ends")
				}
			}
			select {
			case <-changed:
			case <-time.After(20 * time.Second):
				t.Fatal("nobody was told")
			}
			if first == "other" {
				if g.b.len() != rounds {
					t.Fatal("it was upgraded twice")
				}
				if got := textOf(t, d, "b.txt"); got != "there" {
					t.Fatal(got)
				}
			}
			if extra() != "new" || pragma(t, s, "user_version") != len(migrations) {
				t.Fatal("the tables are still old")
			}
			time.Sleep(50 * time.Millisecond) // the idle readers have let go
			close(enough)
			check(t, <-read)
			for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
				if left, _ := filepath.Glob(filepath.Join(s.dir, workPrefix+"view-*")); len(left) == 0 {
					break
				} else if time.Now().After(end) {
					t.Fatal("the copy stays:", left)
				}
			}
			save(t, d, "after.txt", 0, send(t, d, []byte("after")))
			if after, err := d.Info(bg); err != nil || after.Seq <= info.Seq {
				t.Fatal(after, err)
			}
			third, _ := joins(t, g.b)
			equalAll(t, s, third)
			check(t, third.Close())
		})
	}
}

// After a long time away there is much to get. People need not wait for all of it.
func TestSharedOpensBeforeItHasAll(t *testing.T) {
	old := openFor
	defer func() { openFor = old }()
	openFor = 100 * time.Millisecond
	g := newTeam(t, 2)
	check(t, g.stores[1].Refresh(bg))
	check(t, g.stores[1].Close())
	for i := range 40 {
		save(t, g.drives[0], fmt.Sprint(i), 0, send(t, g.drives[0], []byte("hello")))
	}
	e := g.b.line()
	e.hook(func(string, int64) error { time.Sleep(60 * time.Millisecond); return nil }, nil)
	s, err := openEnd(g.stores[1].dir, e, nil)
	check(t, err)
	defer s.Close()
	if seq := s.Shared().Seq; seq == int64(g.b.len()) {
		t.Fatal("it waited for all")
	}
	for end := time.Now().Add(20 * time.Second); s.Shared().Seq < int64(g.b.len()); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the rest never came")
		}
	}
	e.hook(nil, nil)
	equalAll(t, s, g.stores[0])
}

// Opening writes a round too, which does not make the first change a long streak.
func TestSharedFirstWriteDoesNotPause(t *testing.T) {
	t.Parallel()
	s := &Store{sh: &shared{ended: time.Now()}, closing: make(chan struct{})}
	start := time.Now()
	s.giveWay()
	if took := time.Since(start); took > 250*time.Millisecond {
		t.Fatal("it waited", took)
	}
}

// An update changes more than a round can have. Nothing is changed, the files
// stay readable, and people learn what to do.
func TestSharedUpgradeTooLarge(t *testing.T) {
	now := migrations
	forget := func() { schemas.Delete(len(now) + 1) }
	forget()
	defer func() { migrations = now; forget() }()
	for _, offline := range []bool{false, true} {
		t.Run(fmt.Sprint("offline=", offline), func(t *testing.T) {
			migrations = now
			g := newTeam(t, 1)
			e := g.b.line()
			s, err := openEnd(t.TempDir(), e, nil)
			check(t, err)
			save(t, g.drives[0], "a.txt", 0, send(t, g.drives[0], []byte("hello")))
			check(t, s.Refresh(bg))
			check(t, s.Close())
			check(t, g.stores[0].Close())
			rounds := g.b.len()
			migrations = append(slices.Clone(now), `ALTER TABLE drives ADD COLUMN extra TEXT NOT NULL DEFAULT 'new'; CREATE TABLE large (a BLOB); INSERT INTO large VALUES (randomblob(2000000))`)
			if offline {
				e.hook(func(string, int64) error { return errCable }, nil)
			}
			s, err = Open(s.dir, Options{Shared: &roundLimit{e, 1 << 20}, Log: quiet()})
			if err != nil {
				t.Fatal("it does not even open:", err)
			}
			defer s.Close()
			d := g.on(t, s, 0)
			e.hook(nil, nil)
			for try := range 3 { // the first may come before the update was tried
				_, err = d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMkdir, Path: "x"}}})
				if api.CodeOf(err) != api.CodeUnavailable || !strings.Contains(err.Error(), "version of Bonito") {
					t.Fatal(try, err)
				}
			}
			if got := textOf(t, d, "a.txt"); got != "hello" {
				t.Fatal(got)
			}
			for end := time.Now().Add(20 * time.Second); s.Shared().Problem == ""; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("it does not say what is wrong")
				}
			}
			check(t, s.Close())
			// The version from before goes on as if nothing had been.
			migrations = now
			s, err = openEnd(s.dir, g.b.line(), nil)
			check(t, err)
			defer s.Close()
			if g.b.len() != rounds {
				t.Fatal("something went into the storage")
			}
			save(t, g.on(t, s, 0), "b.txt", 0, send(t, g.on(t, s, 0), []byte("there")))
		})
	}
}

// The database got its new tables just before the copy for reading offline is
// made. Such a copy would never go again, and people would see no change.
func TestSharedNoViewOfNewTables(t *testing.T) {
	t.Parallel()
	g := newTeam(t, 1)
	s := g.stores[0]
	check(t, s.call(bg, func() error { return s.alone(bg, s.openView) }))
	save(t, g.drives[0], "a.txt", 0, send(t, g.drives[0], []byte("hello")))
	if got := textOf(t, g.drives[0], "a.txt"); got != "hello" || s.Shared().Upgrade {
		t.Fatal(got)
	}
}

// Rounds that were read ahead stay within a limit.
func TestSharedReadAheadIsBounded(t *testing.T) {
	t.Parallel()
	g := newTeam(t, 2)
	check(t, g.stores[1].Refresh(bg))
	g.ends[1].hook(func(string, int64) error { return errCable }, nil)
	for i := range 4 {
		check(t, g.stores[0].write(bg, func(x *txn) error {
			return x.exec(`INSERT INTO meta (key, value) VALUES (?, zeroblob(12000000))`, fmt.Sprint("large ", i))
		}))
	}
	g.ends[1].hook(nil, nil)
	s := g.stores[1]
	check(t, s.call(bg, func() error {
		held := int64(0)
		for _, one := range s.fetch(bg, s.sh.at.seq+1, 4) {
			held += sizeOf(one.r)
		}
		if held > 30<<20 {
			t.Errorf("%d bytes wait in memory", held)
		}
		return nil
	}))
	equalAll(t, g.stores...)
}

// A change got into the log, its answer was lost, and only a snapshot tells more.
// If the storage goes away right after that, nobody may say that nothing was saved.
func TestSharedDoesNotDenyWhatItSaved(t *testing.T) {
	old := trustFor
	defer func() { trustFor = old }()
	trustFor = 0
	g := newTeam(t, 2)
	d, e := g.drives[1], g.ends[1]
	req := api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{put("a.txt", send(t, d, []byte("hello")))}}
	cut := false
	e.hook(func(string, int64) error {
		if cut {
			return errCable
		}
		return nil
	}, func(call string, _ int64) error {
		switch call {
		case "append":
			check(t, g.stores[0].Refresh(bg))
			g.stores[0].sh.saving.Lock()
			defer g.stores[0].sh.saving.Unlock()
			check(t, g.stores[0].snapshot(bg))
			g.b.forget()
			return remote.ErrUnavailable
		case "restore":
			cut = true
		}
		return nil
	})
	_, err := d.Commit(bg, req)
	if api.CodeOf(err) != api.CodeUnavailable || strings.Contains(err.Error(), "nothing was saved") {
		t.Fatal(err)
	}
	e.hook(nil, nil)
	if _, err := d.Commit(bg, req); err != nil {
		t.Fatal(err)
	}
	equalAll(t, g.stores...)
}

// A copy that does not fit the log any more is no snapshot for others, also not
// when somebody needs one.
func TestSharedMisfitSavesNoSnapshot(t *testing.T) {
	t.Parallel()
	log := &noSnapshot{line: newBucket().line()}
	s, err := Open(t.TempDir(), Options{Shared: log, Log: quiet()})
	check(t, err)
	defer s.Close()
	_, err = s.Setup(bg, "Ada", "x")
	check(t, err)
	check(t, s.call(bg, func() error { s.breaks(errors.New("test")); return nil }))
	log.damaged.Store(true)
	check(t, s.snapshotIfDue(bg, true))
	if log.saved.Load() {
		t.Fatal("others would begin with it")
	}
}

// Bonito was updated and there is much to get. People need not wait for that
// either, and the update ends once all of it is here.
func TestSharedOpensBeforeItIsUpgraded(t *testing.T) {
	old, now := openFor, migrations
	forget := func() { schemas.Delete(len(now) + 1) }
	forget()
	defer func() { openFor, migrations = old, now; forget() }()
	openFor = 100 * time.Millisecond
	g := newTeam(t, 2)
	check(t, g.stores[1].Refresh(bg))
	check(t, g.stores[1].Close())
	for i := range 60 {
		save(t, g.drives[0], fmt.Sprint(i), 0, send(t, g.drives[0], []byte("hello")))
	}
	check(t, g.stores[0].Close())
	migrations = append(slices.Clone(now), `ALTER TABLE drives ADD COLUMN extra TEXT NOT NULL DEFAULT 'new'`)
	e := g.b.line()
	e.hook(func(string, int64) error { time.Sleep(60 * time.Millisecond); return nil }, nil)
	s, err := openEnd(g.stores[1].dir, e, nil)
	check(t, err)
	defer s.Close()
	if !s.Shared().Upgrade {
		t.Fatal("it waited for all")
	}
	check(t, s.read(bg, func(q *conn) error { return q.exec(`SELECT extra FROM drives`) }))
	for end := time.Now().Add(20 * time.Second); s.Shared().Upgrade; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the update never ends")
		}
	}
	e.hook(nil, nil)
	third, _ := joins(t, g.b)
	equalAll(t, s, third)
}
