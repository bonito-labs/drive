package store

import (
	"fmt"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// A second version of the same file still counts against the limit, even
// when we look below both folders together.
func TestHistoryPathCountsVersions(t *testing.T) {
	s, _, drive := owned(t, t.TempDir(), nil)
	defer s.Close()
	d := drive.(*Drive)
	var ops []api.Op
	for i := range maxPathRows - 3 { // docs and its two folders are also versions
		ops = append(ops, smallFile(fmt.Sprintf("docs/%d/%d", i%2, i)))
	}
	commitAll(t, d, ops)
	checkLimit := func(want bool) {
		t.Helper()
		must(t, s.read(bg, func(q *conn) error {
			ids, ok, err := q.everAt([]span{{drive: d.n}}, "docs", "")
			if ok != want || ok && len(ids) != maxPathRows {
				t.Errorf("got %d entries, ok = %v, want ok = %v", len(ids), ok, want)
			}
			return err
		}))
	}
	checkLimit(true)
	e, err := d.Stat(bg, "docs/0/0")
	must(t, err)
	save(t, d, e.Path, e.Rev, text("changed"))
	checkLimit(false)
}

func BenchmarkHistoryPath(b *testing.B) {
	s, _, d := owned(b, b.TempDir(), nil)
	defer s.Close()
	save(b, d, "single/0", 0, text("x"))
	for i := range 256 {
		save(b, d, fmt.Sprintf("wide/%d", i), 0, text("x"))
	}
	for _, path := range []string{"single", "wide", "wide/0"} {
		b.Run(path, func(b *testing.B) {
			opt := api.HistoryOptions{Path: path, Limit: 20}
			for b.Loop() {
				if _, err := d.History(bg, opt); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
