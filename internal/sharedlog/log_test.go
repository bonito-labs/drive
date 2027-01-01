package sharedlog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/remote"
)

// counted is a bucket that notes every call.
type counted struct {
	*remote.Memory
	mu    sync.Mutex
	calls []string
}

func newCounted() *counted {
	b := &counted{Memory: remote.NewMemory()}
	b.Before = func(_ context.Context, call, name string) error {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.calls = append(b.calls, call+" "+name)
		return nil
	}
	return b
}

func (b *counted) take() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	calls := b.calls
	b.calls = nil
	return calls
}

func names(t *testing.T, b remote.Objects, prefix string) (all []string) {
	t.Helper()
	if err := b.List(t.Context(), prefix, "", func(o remote.Object) error {
		all = append(all, o.Name)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return all
}

func connect(t *testing.T, b remote.Objects, o Options) *Log {
	t.Helper()
	l, err := Open(t.Context(), b, o)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func round(seq int64, nonce string, pages ...Page) Round {
	return Round{Seq: seq, Writer: "w", Nonce: nonce, Schema: 3, Time: time.Unix(1700000000, 5).UTC(), PageSize: 4096, Pages: 1 << 20, Changed: pages}
}

func noise(seed uint64, n int) []byte {
	r := rand.New(rand.NewPCG(seed, 0))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

func page(no uint32, seed uint64) Page { return Page{no, noise(seed, 4096)} }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func want(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("got %v, want %v", err, target)
	}
}

func TestOpenAgrees(t *testing.T) {
	for seed := range uint64(30) {
		synctest.Test(t, func(t *testing.T) {
			b := newNetwork(seed)
			ids := make([]string, 5)
			var wg sync.WaitGroup
			for i := range ids {
				wg.Go(func() {
					for ids[i] == "" {
						l, err := Open(t.Context(), b, Options{})
						if err == nil {
							ids[i] = l.ID()
							// It begins to work before others have opened it.
							l.Append(t.Context(), round(1, fmt.Sprint(i)))
						} else if !unclear(err) {
							t.Error(err)
							return
						}
					}
				})
			}
			wg.Wait()
			for _, id := range ids {
				if id != ids[0] {
					t.Errorf("different IDs: %v", ids)
				}
			}
			time.Sleep(10 * day)
		})
	}
}

func TestOpenRefuses(t *testing.T) {
	for _, tt := range []struct {
		name, object, data, text string
		err                      error
	}{
		{name: "newer", object: identityName, data: `{"bonito":"shared drives","format":2,"id":"x"}`, err: ErrNewer},
		{name: "other json", object: identityName, data: `{"a":1}`, text: "did not write"},
		{name: "not json", object: identityName, data: "hello", text: "did not write"},
		{name: "no ID", object: identityName, data: `{"bonito":"shared drives","format":1}`, err: ErrDamaged},
		{name: "other files", object: "photos/cat.jpg", data: "cat", text: "photos/cat.jpg"},
		{name: "in our folder", object: "blocks/" + strings.Repeat("a", 64), data: "x", text: "not empty"},
		{name: "no identity", object: logName(1), data: "x", text: "not empty"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := remote.NewMemory()
			must(t, b.Put(t.Context(), tt.object, []byte(tt.data)))
			_, err := Open(t.Context(), b, Options{})
			if err == nil || !errors.Is(err, tt.err) && tt.err != nil || !strings.Contains(err.Error(), tt.text) {
				t.Fatalf("got %v", err)
			}
			if got := names(t, b, ""); len(got) != 1 {
				t.Errorf("it changed the bucket: %v", got)
			}
		})
	}
	b := remote.NewMemory()
	must(t, b.Put(t.Context(), "x/.emptyFolderPlaceholder", nil))
	// Of a server that keeps its large files in this bucket.
	for _, name := range []string{"bonito.txt", strings.Repeat("a", 64), "files/bonito.txt", "files/" + strings.Repeat("b", 64)} {
		must(t, b.Put(t.Context(), name, []byte("x")))
	}
	connect(t, b, Options{})
}

func TestRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCounted()
		a, c := connect(t, b, Options{}), connect(t, b, Options{})
		b.take()
		expect := func(want ...string) {
			t.Helper()
			if got := b.take(); !reflect.DeepEqual(got, want) {
				t.Errorf("got %q, want %q", got, want)
			}
		}
		must(t, a.Append(t.Context(), round(1, "a", page(1, 1))))
		expect("create " + logName(1))
		want(t, c.Append(t.Context(), round(1, "b", page(1, 1))), ErrTaken)
		_, err := c.Read(t.Context(), 1)
		must(t, err)
		expect("create "+logName(1), "get "+logName(1))
		_, err = c.Read(t.Context(), 2)
		want(t, err, fs.ErrNotExist)
		expect("get " + logName(2))
		time.Sleep(guard)
		_, err = c.Read(t.Context(), 2)
		want(t, err, fs.ErrNotExist)
		expect("get "+logName(2), "get "+identityName, "list "+floorDir)
		must(t, c.Append(t.Context(), round(2, "c")))
		expect("create " + logName(2))
	})
}

func TestLargeRound(t *testing.T) {
	b := newCounted()
	a, c := connect(t, b, Options{}), connect(t, b, Options{})
	r := round(1, "a")
	for i := range uint32(5000) {
		p := Page{i + 1, bytes.Repeat([]byte{byte(i), byte(i >> 8)}, 2048)}
		r.Changed = append(r.Changed, p)
	}
	b.take()

	// Another computer is first. Of the parts only the one that differs is
	// uploaded again.
	must(t, c.Append(t.Context(), round(1, "c")))
	want(t, a.Append(t.Context(), r), ErrTaken)
	before := names(t, b, partsDir)
	if len(before) != 4 {
		t.Errorf("%d parts", len(before))
	}
	r.Seq, r.Nonce = 2, "a2"
	r.Changed[10].Data = noise(1, 4096)
	must(t, a.Append(t.Context(), r))
	if after := names(t, b, partsDir); len(after) != len(before)+1 {
		t.Errorf("%d parts became %d", len(before), len(after))
	}
	got, err := c.Read(t.Context(), 2)
	must(t, err)
	if !reflect.DeepEqual(got, r) {
		t.Error("the round changed on the way")
	}

	must(t, b.Put(t.Context(), before[0], []byte("x")))
	must(t, b.Delete(t.Context(), before[1]))
	_, err = c.Read(t.Context(), 2)
	want(t, err, ErrDamaged)
	if errors.Is(err, fs.ErrNotExist) {
		t.Error("a missing part looks like a missing round")
	}
}

func TestAppendChecks(t *testing.T) {
	b := remote.NewMemory()
	l := connect(t, b, Options{})
	for name, r := range map[string]Round{
		"seq":   round(0, "a"),
		"nonce": round(1, ""),
		"short": round(1, "a", Page{1, []byte("x")}),
		"twice": round(1, "a", page(2, 1), page(2, 2)),
		"zero":  round(1, "a", page(0, 1)),
		"gap":   round(3, "a"),
	} {
		if err := l.Append(t.Context(), r); err == nil || errors.Is(err, ErrUnknown) || errors.Is(err, ErrTaken) {
			t.Errorf("%s: %v", name, err)
		}
	}
	r := round(1, "a", page(9, 1), page(3, 2), page(5, 3))
	r.Pages = 5
	must(t, l.Append(t.Context(), r))
	got, err := l.Read(t.Context(), 1)
	must(t, err)
	if len(got.Changed) != 2 || got.Changed[0].No != 3 || got.Changed[1].No != 5 || r.Changed[0].No != 9 {
		t.Errorf("got %v", got.Changed)
	}
}

func TestLostAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := remote.NewMemory()
		l, other := connect(t, b, Options{}), connect(t, b, Options{})
		lose, refuse := 0, 0
		b.Before = func(_ context.Context, call, _ string) error {
			if call == "create" && refuse > 0 {
				refuse--
				return remote.ErrUnavailable
			}
			return nil
		}
		b.After = func(_ context.Context, call, _ string) error {
			if call == "create" && lose > 0 {
				lose--
				return remote.ErrUnavailable
			}
			return nil
		}
		lose = 1
		must(t, l.Append(t.Context(), round(1, "a")))
		refuse = 1
		must(t, l.Append(t.Context(), round(2, "b")))
		refuse = tries
		want(t, l.Append(t.Context(), round(3, "c")), ErrUnknown)
		_, err := l.Read(t.Context(), 3)
		want(t, err, fs.ErrNotExist)
		must(t, l.Append(t.Context(), round(3, "c")))
		must(t, l.Append(t.Context(), round(3, "c")))
		want(t, other.Append(t.Context(), round(3, "d")), ErrTaken)

		// The program gives up while the answer is under way.
		ctx, cancel := context.WithCancel(t.Context())
		b.After = func(context.Context, string, string) error { cancel(); return context.Canceled }
		want(t, l.Append(ctx, round(4, "e")), ErrUnknown)
		b.After = nil
		r, err := l.Read(t.Context(), 4)
		must(t, err)
		if r.Nonce != "e" {
			t.Errorf("got %q", r.Nonce)
		}

		// A clear refusal is not a lost answer.
		no := errors.New("no")
		b.Before = func(context.Context, string, string) error { return no }
		if err := l.Append(t.Context(), round(5, "f")); !errors.Is(err, no) || errors.Is(err, ErrUnknown) {
			t.Error(err)
		}
	})
}

func TestNewerAndDamagedRounds(t *testing.T) {
	b := remote.NewMemory()
	l := connect(t, b, Options{})
	must(t, l.Append(t.Context(), round(1, "a", page(1, 1))))
	data, err := l.get(t.Context(), logName(1), maxObject)
	must(t, err)
	for i := range data {
		bad := bytes.Clone(data)
		bad[i] ^= 4
		if _, err := decodeHead(bad); !errors.Is(err, ErrDamaged) {
			t.Fatalf("byte %d: %v", i, err)
		}
	}
	newer := resealed(kindRound, version+1, []byte("something else"))
	must(t, b.Put(t.Context(), logName(2), newer))
	want(t, l.Append(t.Context(), round(2, "b")), ErrTaken)
	_, err = l.Read(t.Context(), 2)
	want(t, err, ErrNewer)
	_, err = l.Read(t.Context(), 2)
	want(t, err, ErrNewer)

	must(t, b.Put(t.Context(), logName(2), data))
	_, err = l.Read(t.Context(), 2)
	want(t, err, ErrDamaged)
}

func TestOtherDataInTheBucket(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := remote.NewMemory()
		l := connect(t, b, Options{})
		must(t, l.Append(t.Context(), round(1, "a")))
		for _, name := range names(t, b, "") {
			must(t, b.Delete(t.Context(), name))
		}
		connect(t, b, Options{})
		time.Sleep(guard)
		if err := l.Append(t.Context(), round(2, "b")); err == nil || !strings.Contains(err.Error(), "no longer holds") {
			t.Error(err)
		}
		if _, err := l.Read(t.Context(), 2); err == nil || errors.Is(err, fs.ErrNotExist) {
			t.Error(err)
		}
	})
}

// database writes a file of n pages whose contents depend on the seeds.
func database(t *testing.T, seq int64, seeds ...uint64) (Snapshot, string, []byte) {
	t.Helper()
	var data []byte
	for _, s := range seeds {
		data = append(data, noise(s, chunkSize)...)
	}
	data = data[:len(data)-4096]
	file := filepath.Join(t.TempDir(), "db")
	must(t, os.WriteFile(file, data, 0o600))
	return Snapshot{Seq: seq, Schema: 3, PageSize: 4096, Pages: uint32(len(data) / 4096), Time: time.Now()}, file, data
}

func save(t *testing.T, l *Log, seq int64, seeds ...uint64) []byte {
	t.Helper()
	s, file, data := database(t, seq, seeds...)
	must(t, l.Save(t.Context(), s, file))
	return data
}

func TestOversizedSnapshotChunk(t *testing.T) {
	b := remote.NewMemory()
	l := connect(t, b, Options{})
	save(t, l, 1, 1)
	save(t, l, 2, 2)
	s, err := l.Latest(t.Context())
	must(t, err)
	m, err := l.manifest(t.Context(), s.Name)
	must(t, err)
	must(t, b.Put(t.Context(), m.chunks[0].name(), make([]byte, maxObject+1)))
	want(t, l.Restore(t.Context(), s, filepath.Join(t.TempDir(), "new.db")), ErrDamaged)
	s, err = l.Latest(t.Context())
	must(t, err)
	if s.Seq != 1 {
		t.Fatalf("Latest selected snapshot %d after its oversized chunk failed to restore", s.Seq)
	}
}

func TestSnapshots(t *testing.T) {
	b := newCounted()
	l := connect(t, b, Options{})
	_, err := l.Latest(t.Context())
	want(t, err, fs.ErrNotExist)

	older := save(t, l, 5, 1, 2, 2, 3)
	if got := names(t, b, chunkDir); len(got) != 3 {
		t.Errorf("%d chunks", len(got))
	}
	newer := save(t, l, 6, 1, 2, 9, 3)
	if got := names(t, b, chunkDir); len(got) != 4 {
		t.Errorf("%d chunks", len(got))
	}
	if got := names(t, b, snapDir); len(got) != 2 {
		t.Errorf("a draft stayed: %v", got)
	}

	file := filepath.Join(t.TempDir(), "new.db")
	restore := func() (Snapshot, error) {
		s, err := l.Latest(t.Context())
		must(t, err)
		return s, l.Restore(t.Context(), s, file)
	}
	check := func(data []byte) {
		t.Helper()
		got, err := os.ReadFile(file)
		must(t, err)
		if !bytes.Equal(got, data) {
			t.Error("the file is not the one that was saved")
		}
		if left, _ := os.ReadDir(filepath.Dir(file)); len(left) != 1 {
			t.Errorf("files stayed: %v", left)
		}
	}
	s, err := restore()
	must(t, err)
	check(newer)

	// The chunk that only the newest has is damaged. The file stays as it was
	// and the next try takes the older snapshot.
	m, err := l.manifest(t.Context(), s.Name)
	must(t, err)
	must(t, b.Put(t.Context(), m.chunks[2].name(), deflate(noise(8, chunkSize))))
	_, err = restore()
	want(t, err, ErrDamaged)
	check(newer)
	s, err = restore()
	must(t, err)
	check(older)
	if s.Seq != 5 {
		t.Errorf("got snapshot %d", s.Seq)
	}

	// The next one does not build on the damaged chunk.
	newer = save(t, l, 7, 1, 2, 9, 3)
	s, err = restore()
	must(t, err)
	check(newer)

	// A list that is damaged, and a chunk that is missing.
	must(t, b.Put(t.Context(), s.Name, []byte("x")))
	s, err = l.Latest(t.Context())
	must(t, err)
	if s.Seq != 5 {
		t.Errorf("got snapshot %d", s.Seq)
	}
	m, err = l.manifest(t.Context(), s.Name)
	must(t, err)
	must(t, b.Delete(t.Context(), m.chunks[0].name()))
	want(t, l.Restore(t.Context(), s, file), ErrDamaged)
	_, err = l.Latest(t.Context())
	want(t, err, fs.ErrNotExist)
}

// aged makes a log of n rounds of which Compact has removed all but the last.
func aged(t *testing.T, b remote.Objects, l *Log, n int64) {
	t.Helper()
	for seq := int64(2); seq <= n; seq++ {
		must(t, l.Append(t.Context(), round(seq, fmt.Sprint(seq))))
	}
	save(t, l, n-1, 1)
	time.Sleep(31 * day)
	save(t, l, n, 2)
	must(t, l.Compact(t.Context()))
	if got := names(t, b, logDir); len(got) != int(n) {
		t.Fatalf("Compact removed rounds at once: %v", got)
	}
	time.Sleep(wait)
	must(t, l.Compact(t.Context()))
	if got := names(t, b, logDir); len(got) != 1 {
		t.Fatalf("the rounds are still there: %v", got)
	}
}

func TestComputerThatWasAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := remote.NewMemory()
		away, l := connect(t, b, Options{}), connect(t, b, Options{})
		must(t, away.Append(t.Context(), round(1, "a")))
		aged(t, b, l, 5)

		want(t, away.Append(t.Context(), round(2, "b")), ErrTaken)
		_, err := away.Read(t.Context(), 2)
		want(t, err, ErrCompacted)
		s, err := away.Latest(t.Context())
		must(t, err)
		if s.Seq != 5 {
			t.Errorf("got snapshot %d", s.Seq)
		}
		_, err = away.Read(t.Context(), 6)
		want(t, err, fs.ErrNotExist)
		must(t, away.Append(t.Context(), round(6, "c")))
	})
}

// The request to create round 2 arrives when the name is free again.
func TestCreateThatWasUnderWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := remote.NewMemory()
		away, reader, l := connect(t, b, Options{}), connect(t, b, Options{}), connect(t, b, Options{})
		must(t, away.Append(t.Context(), round(1, "a")))
		type key struct{}
		b.Before = func(ctx context.Context, call, _ string) error {
			if call == "create" && ctx.Value(key{}) != nil {
				time.Sleep(50 * day)
			}
			return nil
		}
		done := make(chan error)
		go func() { done <- away.Append(context.WithValue(t.Context(), key{}, 1), round(2, "late")) }()
		synctest.Wait()
		aged(t, b, l, 5)
		want(t, <-done, ErrUnknown)
		if got := names(t, b, logName(2)); len(got) != 1 {
			t.Fatal("the test did not make the object")
		}
		for _, l := range []*Log{away, reader, l} {
			_, err := l.Read(t.Context(), 2)
			want(t, err, ErrCompacted)
		}
		time.Sleep(day)
		must(t, l.Compact(t.Context()))
		if got := names(t, b, logName(2)); len(got) != 0 {
			t.Error("the object stays")
		}
	})
}

// A computer with a clock that is years ahead compacts right after the
// snapshots, and still nobody who works with a recent look is overtaken.
func TestCompactWithWrongClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := remote.NewMemory()
		wrong := connect(t, b, Options{Now: func() time.Time { return time.Now().Add(9999 * day) }})
		for seq := range int64(4) {
			must(t, wrong.Append(t.Context(), round(seq+1, fmt.Sprint(seq))))
		}
		save(t, wrong, 2, 1)
		s, file, _ := database(t, 4, 2)
		s.Time = wrong.now()
		must(t, wrong.Save(t.Context(), s, file))
		must(t, wrong.Compact(t.Context()))
		if got := names(t, b, floorDir); len(got) != 1 {
			t.Fatalf("got floors %v", got)
		}
		time.Sleep(wait - time.Second)
		must(t, wrong.Compact(t.Context()))
		if got := names(t, b, logDir); len(got) != 4 {
			t.Errorf("rounds went too early: %v", got)
		}
		time.Sleep(time.Second)
		must(t, wrong.Compact(t.Context()))
		if got := names(t, b, logDir); len(got) != 2 {
			t.Errorf("rounds that are left: %v", got)
		}
	})
}

func TestCompactKeepsRoundsOfDamagedSnapshots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := remote.NewMemory()
		l := connect(t, b, Options{})
		for seq := range int64(4) {
			must(t, l.Append(t.Context(), round(seq+1, fmt.Sprint(seq))))
		}
		save(t, l, 2, 1)
		time.Sleep(31 * day)
		save(t, l, 3, 2)
		must(t, l.Compact(t.Context()))
		s, err := l.Latest(t.Context())
		must(t, err)
		must(t, b.Put(t.Context(), s.Name, []byte("x")))
		for range 3 {
			time.Sleep(wait)
			must(t, l.Compact(t.Context()))
		}
		if got := names(t, b, logDir); len(got) != 4 {
			t.Errorf("rounds that are left: %v", got)
		}
		s, err = l.Latest(t.Context())
		must(t, err)
		if s.Seq != 2 {
			t.Errorf("got snapshot %d", s.Seq)
		}
	})
}

func TestCompactRemovesOldSnapshotsAndParts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := remote.NewMemory()
		l := connect(t, b, Options{})
		large := round(1, "a")
		for i := range uint32(2100) {
			large.Changed = append(large.Changed, Page{i + 1, make([]byte, 4096)})
		}
		must(t, l.Append(t.Context(), large))
		seq := int64(1)
		step := func(n int64) {
			for range n {
				seq++
				must(t, l.Append(t.Context(), round(seq, fmt.Sprint(seq))))
			}
		}
		step(reach - 1)
		save(t, l, seq, 1, 2)
		time.Sleep(31 * day)
		step(1)
		save(t, l, seq, 1, 3)
		must(t, l.Compact(t.Context()))
		time.Sleep(wait)
		must(t, l.Compact(t.Context()))
		// Round 1001 could still use a part of round 1, and is there.
		if got := names(t, b, partsDir); len(got) == 0 {
			t.Fatal("the parts went too early")
		}
		for i := range uint64(6) {
			step(1)
			save(t, l, seq, 1, 4+i)
			must(t, l.Compact(t.Context()))
			time.Sleep(10 * day)
		}
		for range 3 {
			time.Sleep(wait)
			must(t, l.Compact(t.Context()))
		}
		if got := names(t, b, partsDir); len(got) != 0 {
			t.Errorf("parts stay: %v", got)
		}
		if got := names(t, b, snapDir); len(got) > 3 {
			t.Errorf("snapshots stay: %v", got)
		}
		if got := names(t, b, chunkDir); len(got) > 4 {
			t.Errorf("%d chunks stay", len(got))
		}
		if got := names(t, b, floorDir); len(got) != 1 {
			t.Errorf("floors stay: %v", got)
		}
	})
}

// A snapshot is uploaded for days, over a line so slow that Compact would take
// a draft of that age for abandoned.
func TestSlowSave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := remote.NewMemory()
		saver, l := connect(t, b, Options{}), connect(t, b, Options{})
		must(t, l.Append(t.Context(), round(1, "a")))
		b.Before = func(_ context.Context, call, name string) error {
			if call == "create" && strings.HasPrefix(name, chunkDir) {
				time.Sleep(10 * time.Minute)
			}
			return nil
		}
		seeds := make([]uint64, 3*batch)
		for i := range seeds {
			seeds[i] = uint64(i)
		}
		s, file, _ := database(t, 1, seeds...)
		done := make(chan error)
		go func() { done <- saver.Save(t.Context(), s, file) }()
		for running := true; running; {
			select {
			case err := <-done:
				must(t, err)
				running = false
			case <-time.After(30 * time.Minute):
				must(t, l.Compact(t.Context()))
			}
		}
		s, err := l.Latest(t.Context())
		must(t, err)
		must(t, l.Restore(t.Context(), s, filepath.Join(t.TempDir(), "x")))

		// Now the computer sleeps in the middle for longer than a draft lives.
		// Save must not leave a snapshot without its chunks.
		b.Before = func(_ context.Context, call, name string) error {
			if call == "create" && strings.HasPrefix(name, chunkDir) {
				time.Sleep(5 * wait)
			}
			return nil
		}
		s, file, _ = database(t, 2, 100, 101)
		go func() { done <- saver.Save(t.Context(), s, file) }()
		for range 4 {
			time.Sleep(wait)
			must(t, l.Compact(t.Context()))
		}
		if err := <-done; err == nil {
			t.Error("Save did not notice that its draft was gone")
		}
		if s, err := l.Latest(t.Context()); err != nil || s.Seq != 1 {
			t.Errorf("got %v, %v", s, err)
		}
		must(t, l.Compact(t.Context()))
		if got := names(t, b, chunkDir); len(got) != len(seeds) {
			t.Errorf("%d chunks stay", len(got)-len(seeds))
		}
	})
}

// A whole Save happens between any two requests of Compact.
func TestSaveDuringCompact(t *testing.T) {
	for at := int64(1); ; at++ {
		b := remote.NewMemory()
		saver, l := connect(t, b, Options{}), connect(t, b, Options{})
		save(t, l, 1, 1, 2)
		save(t, l, 2, 1, 3)
		var n atomic.Int64
		b.Before = func(context.Context, string, string) error {
			if n.Add(1) == at {
				save(t, saver, 3, 1, 4)
			}
			return nil
		}
		must(t, l.Compact(t.Context()))
		b.Before = nil
		if n.Load() < at {
			return
		}
		s, err := l.Latest(t.Context())
		must(t, err)
		if s.Seq != 3 {
			t.Errorf("before request %d: the newest good snapshot is %d", at, s.Seq)
		}
	}
}

// What an interrupted Save uploaded is not uploaded again.
func TestSaveGoesOn(t *testing.T) {
	b := newCounted()
	l := connect(t, b, Options{})
	s, file, data := database(t, 1, 1, 2, 3, 4, 5, 6)
	n := 0
	count := b.Before
	b.Before = func(ctx context.Context, call, name string) error {
		if count(ctx, call, name); call == "create" && strings.HasPrefix(name, chunkDir) {
			b.mu.Lock()
			defer b.mu.Unlock()
			if n++; n > 3 {
				return remote.ErrUnavailable
			}
		}
		return nil
	}
	want(t, l.Save(t.Context(), s, file), remote.ErrUnavailable)
	b.Before = count
	must(t, l.Save(t.Context(), s, file))
	if got := names(t, b, chunkDir); len(got) != 6 {
		t.Errorf("%d chunks", len(got))
	}
	s, err := l.Latest(t.Context())
	must(t, err)
	out := filepath.Join(t.TempDir(), "x")
	must(t, l.Restore(t.Context(), s, out))
	if got, _ := os.ReadFile(out); !bytes.Equal(got, data) {
		t.Error("the file is not the one that was saved")
	}
}

func TestPassed(t *testing.T) {
	now := time.Now()
	if least, most := passed(now, now.Round(0).Add(-time.Minute)); least >= 0 || most < guard {
		t.Errorf("a clock that was set back: %v, %v", least, most)
	}
	if _, most := passed(time.Time{}, now); most < guard {
		t.Errorf("never looked: %v", most)
	}
}

func resealed(kind, version byte, body []byte) []byte {
	data := seal(kind, body)
	data[4] = version
	sum := sealSum(data)
	copy(data[5:], sum[:])
	return data
}

func FuzzDecode(f *testing.F) {
	h := head{Round: round(7, "n"), id: "id", packed: pack([]Page{page(1, 1), page(9, 2)})}
	f.Add(h.encode()[sealSize:])
	h.packed, h.parts = nil, []part{{base: 7}, {base: 2}}
	f.Add(h.encode()[sealSize:])
	m := manifest{Snapshot: Snapshot{Seq: 3, PageSize: 512, Pages: 3000}, id: "id", chunks: make([]chunk, 2)}
	f.Add(m.encode()[sealSize:])
	f.Add(pack([]Page{page(1, 1), page(9, 2)}))
	f.Fuzz(func(t *testing.T, body []byte) {
		decodeHead(body)
		decodeManifest(body)
		if h, err := decodeHead(seal(kindRound, body)); err == nil {
			again, err := decodeHead(h.encode())
			if err != nil || !reflect.DeepEqual(again, h) {
				t.Errorf("%v became %v, %v", h, again, err)
			}
			unpack(h.packed, h.PageSize, h.Pages)
		}
		if m, err := decodeManifest(seal(kindSnap, body)); err == nil {
			again, err := decodeManifest(m.encode())
			if err != nil || !reflect.DeepEqual(again, m) {
				t.Errorf("%v became %v, %v", m, again, err)
			}
		}
		for _, raw := range [][]byte{body, deflate(body)} {
			pages, err := unpack(raw, 512, 1000)
			for i, p := range pages {
				if err != nil || len(p.Data) != 512 || p.No == 0 || p.No > 1000 || i > 0 && pages[i-1].No >= p.No {
					t.Errorf("page %d is wrong", p.No)
				}
			}
		}
	})
}

func TestInflateLimit(t *testing.T) {
	_, err := inflate(deflate(make([]byte, 1001)), 1000)
	want(t, err, ErrDamaged)
}
