package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

type remoteConfig struct {
	url, drive, token, pin, run string
	shards, shard               int
}

type remoteReport struct {
	Folder       string  `json:"folder"`
	Shards       int     `json:"shards"`
	Shard        int     `json:"shard"`
	Coordination float64 `json:"coordination_seconds"`
}

func measureRemote(ctx context.Context, o options, c remoteConfig, log io.Writer) (report, error) {
	if err := o.validate(); err != nil {
		return report{}, err
	}
	u, err := url.Parse(c.url)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || c.drive == "" || c.token == "" {
		return report{}, errors.New("set BONITO_URL to a server URL and supply BONITO_DRIVE and BONITO_TOKEN separately")
	}
	ip, _ := netip.ParseAddr(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && c.pin == "" && ip.IsLoopback()) {
		return report{}, errors.New("remote benchmarks require HTTPS except on a loopback IP")
	}
	if c.shards < 1 || c.shards > 1024 || c.shard < 0 || c.shard >= c.shards {
		return report{}, errors.New("need 1-1024 shards and a zero-based shard index")
	}
	if c.shards == 1 && c.run == "" {
		c.run = api.NewKey()
	}
	if len(c.run) != 26 || strings.Trim(c.run, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
		return report{}, errors.New("use -new-run once and pass the same fresh ID with -run on every shard")
	}
	r := &remoteReport{Folder: "bonito-bench-" + c.run, Shard: c.shard, Shards: c.shards}
	fmt.Fprintf(log, "Writing to %s (shard %d). Leave it in place until all shards finish.\n", r.Folder, c.shard)
	workers := make([]worker, o.Agents)
	for i := range workers {
		id := c.shard*o.Agents + i
		name := fmt.Sprintf("worker-%d", id)
		account := client.New(client.Config{URL: c.url, Token: c.token, Fingerprint: c.pin, Session: r.Folder + "-" + name, Patience: -1})
		d, err := account.Open(ctx, c.drive)
		if err != nil {
			return report{}, fmt.Errorf("open %s: %w", name, err)
		}
		workers[i] = worker{drive: d, path: r.Folder + "/" + name + ".bin", data: make([]byte, o.Bytes)}
		binary.LittleEndian.PutUint64(workers[i].data, uint64(id))
	}
	return handoffs(ctx, o, workers, r)
}

func (r *remoteReport) path(shard, round, i int) string {
	return fmt.Sprintf("%s/s%d/r%d/worker-%d.bin", r.Folder, shard, round, i)
}

// In distributed runs every round has fresh paths so a fast writer can
// never replace a file before its remote reader verifies it. Each shard
// publishes its revisions once and polls only one marker on its neighbor.
func (r *remoteReport) exchange(ctx context.Context, o options, round int, workers []worker) ([]worker, error) {
	d := workers[0].drive
	marker := func(shard int) string { return fmt.Sprintf("%s/s%d/r%d/ready.bin", r.Folder, shard, round) }
	buf := make([]byte, 8*(4+len(workers)))
	for i, v := range []int{r.Shards, o.Agents, o.Bytes, o.Rounds} {
		binary.LittleEndian.PutUint64(buf[i*8:], uint64(v))
	}
	for i, w := range workers {
		binary.LittleEndian.PutUint64(buf[32+i*8:], uint64(w.rev))
	}
	op := api.Op{Kind: api.OpPut, Path: marker(r.Shard), Content: &api.Content{Size: int64(len(buf)), Inline: buf}}
	if _, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}}); err != nil {
		return nil, err
	}
	next := (r.Shard + 1) % r.Shards
	var e api.Entry
	for {
		var err error
		e, err = d.Stat(ctx, marker(next))
		if err == nil {
			break
		}
		if api.CodeOf(err) != api.CodeNotFound {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for shard %d: %w", next, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	_, other, err := api.ReadFile(ctx, d, e.ID, e.Rev, api.MaxInline)
	if err != nil {
		return nil, err
	}
	if len(other) != len(buf) || string(other[:32]) != string(buf[:32]) {
		return nil, fmt.Errorf("workload differs on shard %d", next)
	}
	peers := make([]worker, len(workers))
	for i := range peers {
		data := make([]byte, o.Bytes)
		binary.LittleEndian.PutUint64(data, uint64(next*o.Agents+i))
		binary.LittleEndian.PutUint64(data[8:], uint64(round))
		peers[i] = worker{path: r.path(next, round, i), data: data, rev: int64(binary.LittleEndian.Uint64(other[32+i*8:]))}
	}
	return peers, nil
}
