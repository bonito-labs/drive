package store

import (
	"fmt"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// BenchmarkSharedCommit compares a small commit in shared data with one in data
// of a single computer, with and without the time that a real storage takes.
func BenchmarkSharedCommit(b *testing.B) {
	run := func(b *testing.B, d api.Drive) {
		i := 0
		for b.Loop() {
			i++
			save(b, d, fmt.Sprintf("%d/%d.txt", i%100, i), 0, &api.Content{Size: 5, Inline: []byte("hello")})
		}
	}
	b.Run("alone", func(b *testing.B) {
		s, _, d := owned(b, b.TempDir(), nil)
		defer s.Close()
		run(b, d)
	})
	for _, delay := range []time.Duration{0, 100 * time.Millisecond} {
		b.Run(fmt.Sprint("shared/", delay), func(b *testing.B) {
			g := newTeam(b, 1)
			g.ends[0].hook(func(string, int64) error { time.Sleep(delay); return nil }, nil)
			run(b, g.drives[0])
		})
	}
}

// BenchmarkSharedApply takes a round of some 40 MB from another computer.
func BenchmarkSharedApply(b *testing.B) {
	g := newTeam(b, 2)
	fill := noise(3000)
	for b.Loop() {
		b.StopTimer()
		check(b, g.stores[0].write(bg, func(x *txn) error {
			return x.exec(`INSERT INTO meta (key, value) WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 10000)
				SELECT 'fill' || i, ?1 || randomblob(8) FROM n WHERE true ON CONFLICT DO UPDATE SET value = excluded.value`, fill)
		}))
		g.b.mu.Lock()
		b.SetBytes(sizeOf(g.b.rounds[int64(len(g.b.rounds))]))
		g.b.mu.Unlock()
		b.StartTimer()
		check(b, g.stores[1].Refresh(bg))
	}
}
