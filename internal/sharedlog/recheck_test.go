package sharedlog

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/remote"
)

// small is a bucket that takes nothing more once it is full.
type small struct {
	*remote.Memory
	mu    sync.Mutex
	limit int64 // 0 for none
}

func (b *small) Create(ctx context.Context, name string, data []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit > 0 {
		used := int64(len(data))
		if err := b.List(ctx, "", "", func(o remote.Object) error { used += o.Size; return nil }); err != nil {
			return err
		}
		if used > b.limit {
			return remote.ErrFull
		}
	}
	return b.Memory.Create(ctx, name, data)
}

// The storage is full to the last byte and holds no rubbish. The floor finds no
// room, and without it no round can go.
func TestFullStorageRecovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &small{Memory: remote.NewMemory()}
		l := connect(t, b, Options{})
		seq := int64(0)
		for i := range uint64(3) {
			for range 20 {
				seq++
				must(t, l.Append(t.Context(), round(seq, "n", page(1, uint64(seq)))))
			}
			save(t, l, seq, i, i+10)
			time.Sleep(8 * day)
		}
		must(t, b.List(t.Context(), "", "", func(o remote.Object) error { b.limit += o.Size; return nil }))
		want(t, l.Append(t.Context(), round(seq+1, "n", page(1, 1))), remote.ErrFull)
		for range 24 {
			l.Compact(t.Context())
			time.Sleep(time.Hour)
		}
		must(t, l.Append(t.Context(), round(seq+1, "n", page(1, 1))))
		if left := names(t, b, logDir); len(left) > 41 {
			t.Errorf("%d rounds stay", len(left))
		}
		s, err := l.Latest(t.Context())
		must(t, err)
		if s.Seq != seq {
			t.Fatal("the newest snapshot is gone:", s.Seq)
		}
		must(t, l.Restore(t.Context(), s, filepath.Join(t.TempDir(), "db")))
	})
}

// A computer cannot read a round. Another one that can learns that it should
// save a snapshot, and only until there is one.
func TestDamagedRoundIsWanted(t *testing.T) {
	b := remote.NewMemory()
	l, other := connect(t, b, Options{}), connect(t, b, Options{})
	for seq := int64(1); seq <= 3; seq++ {
		must(t, l.Append(t.Context(), round(seq, "n")))
	}
	save(t, l, 1, 1)
	must(t, b.Put(t.Context(), logName(2), []byte("rubbish")))
	for range 2 {
		_, err := other.Read(t.Context(), 2)
		want(t, err, ErrDamaged)
		if !strings.Contains(err.Error(), "bonito cloud disconnect") {
			t.Fatal("no way out:", err)
		}
	}
	s, err := l.Latest(t.Context())
	must(t, err)
	if s.Seq != 1 || s.Wanted != 2 {
		t.Fatalf("%+v", s)
	}
	must(t, l.Compact(t.Context()))
	if got := names(t, b, wantedDir); len(got) != 1 {
		t.Fatal("nobody would learn of it:", got)
	}
	save(t, l, 3, 2)
	if s, err = other.Latest(t.Context()); err != nil || s.Seq != 3 {
		t.Fatal(s, err)
	}
	must(t, l.Compact(t.Context()))
	if got := names(t, b, wantedDir); len(got) != 0 {
		t.Fatal(got)
	}
}

// One bad answer is no damage.
func TestDamagedOnItsWay(t *testing.T) {
	b := &garbled{Memory: remote.NewMemory()}
	l := connect(t, b, Options{})
	must(t, l.Append(t.Context(), round(1, "n")))
	b.next = true
	_, err := l.Read(t.Context(), 1)
	must(t, err)
	if got := names(t, b, wantedDir); len(got) != 0 {
		t.Fatal(got)
	}
	_, err = l.Read(t.Context(), 2)
	want(t, err, fs.ErrNotExist)
}

type garbled struct {
	*remote.Memory
	next bool
}

func (b *garbled) Get(ctx context.Context, name string, offset, length int64) (io.ReadCloser, error) {
	if b.next && strings.HasPrefix(name, logDir) {
		b.next = false
		return io.NopCloser(strings.NewReader("half of it")), nil
	}
	return b.Memory.Get(ctx, name, offset, length)
}

// Pages that compress well make a small upload that fills the memory of every
// computer. Neither side has anything to do with such a round.
func TestRoundTooLarge(t *testing.T) {
	old := maxRound
	defer func() { maxRound = old }()
	b := remote.NewMemory()
	l := connect(t, b, Options{})
	r := round(1, "a")
	for i := range uint32(5000) {
		r.Changed = append(r.Changed, Page{i + 1, bytes.Repeat([]byte{byte(i), byte(i >> 8)}, 2048)})
	}
	maxRound = 5000*4096 - 1
	want(t, l.Append(t.Context(), r), ErrTooLarge)
	if left := append(names(t, b, logDir), names(t, b, partsDir)...); len(left) > 0 {
		t.Error("it was sent:", left)
	}
	maxRound++
	must(t, l.Append(t.Context(), r))
	if _, err := l.Read(t.Context(), 1); err != nil {
		t.Error(err)
	}
	maxRound--
	_, err := l.Read(t.Context(), 1)
	want(t, err, ErrDamaged)
}

// A computer that cannot read a round asks again later: its first wish goes once
// there is a snapshot, and that one can turn out to be damaged as well.
func TestWantedAgain(t *testing.T) {
	b := remote.NewMemory()
	at := time.Now()
	now := func() time.Time { return at }
	l, other := connect(t, b, Options{Now: now}), connect(t, b, Options{Now: now})
	for seq := int64(1); seq <= 3; seq++ {
		must(t, l.Append(t.Context(), round(seq, "n")))
	}
	save(t, l, 1, 1)
	must(t, b.Put(t.Context(), logName(2), []byte("rubbish")))
	_, err := other.Read(t.Context(), 2)
	want(t, err, ErrDamaged)
	save(t, l, 3, 2)
	must(t, l.Compact(t.Context()))
	for _, name := range names(t, b, snapDir+"0000000000000000003") {
		must(t, b.Put(t.Context(), name, []byte("rubbish")))
	}
	at = at.Add(2 * time.Hour)
	_, err = other.Read(t.Context(), 2)
	want(t, err, ErrDamaged)
	if s, err := l.Latest(t.Context()); err != nil || s.Seq != 1 || s.Wanted != 2 {
		t.Fatalf("nobody learns that a snapshot is needed again: %+v %v", s, err)
	}
}

// Two rounds are damaged, and a computer has only the first of them. It can
// still help one that has neither.
func TestWantedTwice(t *testing.T) {
	b := remote.NewMemory()
	l, other := connect(t, b, Options{}), connect(t, b, Options{})
	for seq := int64(1); seq <= 6; seq++ {
		must(t, l.Append(t.Context(), round(seq, "n")))
	}
	save(t, l, 2, 1)
	for _, seq := range []int64{2, 3, 6} {
		must(t, b.Put(t.Context(), logName(seq), []byte("rubbish")))
		_, err := other.Read(t.Context(), seq)
		want(t, err, ErrDamaged)
	}
	if s, err := l.Latest(t.Context()); err != nil || s.Wanted != 3 {
		t.Fatalf("%+v %v", s, err)
	}
	save(t, l, 5, 2)
	if s, err := l.Latest(t.Context()); err != nil || s.Wanted != 6 {
		t.Fatalf("%+v %v", s, err)
	}
}

// Several large rounds that are read at once do not all fill the memory at once.
func TestLargeRoundsOneByOne(t *testing.T) {
	b := &parallel{Memory: remote.NewMemory()}
	l := connect(t, b, Options{})
	for seq := int64(1); seq <= 4; seq++ {
		r := round(seq, "a")
		for i := range uint32(5000) {
			r.Changed = append(r.Changed, Page{i + 1, bytes.Repeat([]byte{byte(i), byte(i >> 8), byte(seq), 0}, 1024)})
		}
		must(t, l.Append(t.Context(), r))
	}
	l = connect(t, b, Options{})
	var group sync.WaitGroup
	for seq := int64(1); seq <= 4; seq++ {
		group.Go(func() {
			if _, err := l.Read(t.Context(), seq); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	if b.rounds > 1 {
		t.Fatal(b.rounds, "large rounds were loaded side by side")
	}
}

// parallel counts of how many rounds parts are read at the same time.
type parallel struct {
	*remote.Memory
	mu     sync.Mutex
	now    map[string]int
	rounds int
}

func (b *parallel) Get(ctx context.Context, name string, offset, length int64) (io.ReadCloser, error) {
	if rest, ok := strings.CutPrefix(name, partsDir); ok {
		base, _, _ := strings.Cut(rest, "/")
		b.mu.Lock()
		if b.now == nil {
			b.now = map[string]int{}
		}
		b.now[base]++
		b.rounds = max(b.rounds, len(b.now))
		b.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		defer func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.now[base]--; b.now[base] == 0 {
				delete(b.now, base)
			}
		}()
	}
	return b.Memory.Get(ctx, name, offset, length)
}
