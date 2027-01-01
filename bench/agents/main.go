// Command agents measures concurrent file handoffs on a disposable local drive.
package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http/httptest"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/server"
)

type options struct {
	Agents int `json:"agents"`
	Rounds int `json:"rounds"`
	Bytes  int `json:"bytes_per_file"`
}

type latency struct {
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	P99 float64 `json:"p99"`
}

type report struct {
	options
	Elapsed float64 `json:"elapsed_seconds"`
	Rate    float64 `json:"operations_per_second"`
	Reads   int     `json:"verified_reads"`
	Write   latency `json:"write_ms"`
	Read    latency `json:"read_ms"`
	Go      string  `json:"go_version"`
	OS      string  `json:"os"`
	Arch    string  `json:"arch"`
	Procs   int     `json:"gomaxprocs"`
}

func main() {
	var o options
	flag.IntVar(&o.Agents, "agents", 16, "concurrent clients with separate tokens")
	flag.IntVar(&o.Rounds, "rounds", 10, "timed rounds after one warmup")
	flag.IntVar(&o.Bytes, "bytes", 1024, "inline bytes per file")
	timeout := flag.Duration("timeout", 2*time.Minute, "deadline including setup")
	flag.Parse()
	if flag.NArg() != 0 || *timeout <= 0 {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	result, err := measure(ctx, o)
	cancel()
	stop()
	if err == nil {
		err = json.NewEncoder(os.Stdout).Encode(result)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "agents:", err)
		os.Exit(1)
	}
}

type worker struct {
	drive api.Drive
	path  string
	data  []byte
	rev   int64
}

func measure(ctx context.Context, o options) (out report, err error) {
	if o.Agents < 1 || o.Agents > 1024 || o.Rounds < 1 || o.Rounds > 1_000_000/o.Agents ||
		o.Bytes < 16 || o.Bytes > api.MaxInline {
		return out, fmt.Errorf("need 1–1024 agents, 1–1000000 total timed writes and 16–%d bytes", api.MaxInline)
	}
	dir, err := os.MkdirTemp("", "bonito-agents-*")
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	s, err := server.New(server.Config{Data: dir, Name: "benchmark"})
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	http := httptest.NewServer(s)
	defer http.Close()
	admin, err := s.Store.Setup(ctx, "benchmark", "setup")
	if err != nil {
		return out, err
	}
	owner := client.New(client.Config{URL: http.URL, Token: admin.Secret})
	info, err := owner.CreateDrive(ctx, "handoffs")
	if err != nil {
		return out, err
	}
	workers := make([]worker, o.Agents)
	for i := range workers {
		name := fmt.Sprintf("worker-%d", i)
		token, err := owner.CreateToken(ctx, api.TokenRequest{Label: name, Kind: api.AgentToken,
			Grants: []api.Grant{{Drive: info.ID, Write: true}}})
		if err != nil {
			return out, fmt.Errorf("create %s: %w", name, err)
		}
		account := client.New(client.Config{URL: http.URL, Token: token.Secret, Session: name, Patience: -1})
		d, err := account.Open(ctx, info.ID)
		if err != nil {
			return out, err
		}
		workers[i] = worker{drive: d, path: name + ".bin", data: make([]byte, o.Bytes)}
		binary.LittleEndian.PutUint64(workers[i].data, uint64(i))
	}
	n := o.Agents * o.Rounds
	writes, reads := make([]time.Duration, n), make([]time.Duration, n)
	var start time.Time
	for round := 0; round <= o.Rounds; round++ {
		// Reuse the first sample slots for warmup, then overwrite them.
		offset := max(0, round-1) * o.Agents
		if round == 1 {
			start = time.Now()
		}
		err = parallel(writes[offset:offset+o.Agents], func(i int) error {
			w := &workers[i]
			binary.LittleEndian.PutUint64(w.data[8:], uint64(round))
			op := api.Op{Kind: api.OpPut, Path: w.path, Base: w.rev, Content: &api.Content{Size: int64(o.Bytes), Inline: w.data}}
			r, err := w.drive.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}})
			if err != nil {
				return err
			}
			if r.Seq <= w.rev {
				return fmt.Errorf("revision did not advance for %s", w.path)
			}
			w.rev = r.Seq
			return nil
		})
		if err != nil {
			return out, fmt.Errorf("round %d write: %w", round, err)
		}
		err = parallel(reads[offset:offset+o.Agents], func(i int) error {
			d := workers[i].drive
			peer := workers[(i+1)%len(workers)]
			entry, err := d.Stat(ctx, peer.path)
			if err != nil {
				return err
			}
			if entry.Rev != peer.rev {
				return fmt.Errorf("%s at revision %d, expected %d", peer.path, entry.Rev, peer.rev)
			}
			_, data, err := api.ReadFile(ctx, d, entry.ID, entry.Rev, int64(o.Bytes))
			if err != nil {
				return err
			}
			if !bytes.Equal(data, peer.data) {
				return fmt.Errorf("unexpected content in %s at revision %d", peer.path, peer.rev)
			}
			return nil
		})
		if err != nil {
			return out, fmt.Errorf("round %d read: %w", round, err)
		}
	}
	elapsed := time.Since(start).Seconds()
	return report{options: o, Elapsed: elapsed, Rate: float64(2*n) / elapsed, Reads: n,
		Write: percentiles(writes), Read: percentiles(reads), Go: runtime.Version(),
		OS: runtime.GOOS, Arch: runtime.GOARCH, Procs: runtime.GOMAXPROCS(0)}, nil
}

// The barrier keeps the next round from changing any path before all peers
// verified the current version. All workers exit before we report an error.
func parallel(samples []time.Duration, op func(int) error) error {
	var wg sync.WaitGroup
	errs := make([]error, len(samples))
	ready := make(chan struct{})
	for i := range samples {
		wg.Go(func() {
			<-ready
			start := time.Now()
			errs[i] = op(i)
			samples[i] = time.Since(start)
		})
	}
	close(ready)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			return fmt.Errorf("worker %d: %w", i, err)
		}
	}
	return nil
}

func percentiles(samples []time.Duration) latency {
	slices.Sort(samples)
	at := func(p int) float64 {
		return float64(samples[(p*len(samples)-1)/100]) / float64(time.Millisecond)
	}
	return latency{P50: at(50), P95: at(95), P99: at(99)}
}
