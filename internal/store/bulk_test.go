package store

import (
	"crypto/rand"
	"fmt"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// BenchmarkBulkCommit saves folders of 1,000 files of 4 KB, one commit each,
// into a drive that has BONITO_BENCH_FILES files already.
func BenchmarkBulkCommit(b *testing.B) {
	had, _ := strconv.Atoi(os.Getenv("BONITO_BENCH_FILES"))
	s, _, d := owned(b, b.TempDir(), time.Now)
	defer s.Close()
	next := 0
	save := func(size int) time.Duration {
		req := api.CommitRequest{Key: api.NewKey()}
		for i := range 1000 {
			data := make([]byte, size)
			rand.Read(data)
			req.Ops = append(req.Ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("in/%04d/file-%d.txt", next, i), Content: &api.Content{Size: int64(size), Inline: data}})
		}
		next++
		start := time.Now()
		if _, err := d.Commit(b.Context(), req); err != nil {
			b.Fatal(err)
		}
		return time.Since(start)
	}
	for next*1000 < had {
		save(16)
	}
	var took []time.Duration
	for b.Loop() {
		took = append(took, save(4096))
	}
	slices.Sort(took)
	b.ReportMetric(float64(took[len(took)/2].Milliseconds()), "p50-ms")
	b.ReportMetric(float64(took[len(took)*95/100].Milliseconds()), "p95-ms")
}
