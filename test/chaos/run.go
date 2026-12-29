package chaos

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// Target is a drive that can be opened by several callers and killed.
type Target interface {
	// Open keeps working across a Crash.
	Open(g apitest.Grant) (api.Drive, error)
	// Crash stops the server without warning and starts it again.
	Crash() error
}

// Fault is something Storm does to the target from outside, such as filling its disk.
type Fault struct {
	Name  string
	Every time.Duration // on average
	Break func() error
	Heal  func() error // may be nil
}

// Plan decides everything random about a run.
type Plan struct {
	Seed     uint64
	Clients  int
	Steps    int           // for Simulate
	Duration time.Duration // for Storm
	Blob     int           // size of large files, default 100 kB
	Faults   func(seed uint64) []Fault
}

func start(t Target, p Plan) (*Record, []*client, error) {
	rec := &Record{}
	var clients []*client
	for i := range max(2, p.Clients) {
		name := fmt.Sprintf("c%d", i)
		g := apitest.Grant{Actor: api.Actor{User: fmt.Sprintf("usr_%d", i%3), Name: fmt.Sprintf("User %d", i%3), Label: name}}
		switch i % 4 {
		case 1:
			g.Actor.Kind = api.AgentToken
		case 3:
			g.Actor.Kind, g.Prefix = api.AgentToken, "team"
		}
		d, err := t.Open(g)
		if err != nil {
			return nil, nil, err
		}
		rng := rand.New(rand.NewPCG(p.Seed, uint64(100+i)))
		c := &client{name: name, grant: g, rng: rng, rec: rec, blob: p.Blob}
		if c.blob == 0 {
			c.blob = 100_000
		}
		c.d = &network{Drive: d, rng: rand.New(rand.NewPCG(p.Seed, uint64(1000+i))), rec: rec, who: name}
		c.restart()
		clients = append(clients, c)
		c.person = clients[0]
		if i == 0 {
			// A grant needs its folder.
			c.commit(context.Background(), []api.Op{{Kind: api.OpMkdir, Path: "team"}}, [][]byte{nil}, nil, nil)
			for c.pending != nil {
				c.send(context.Background())
			}
		}
	}
	return rec, clients, nil
}

// finish heals everything, lets each client send what it still has, and checks the result.
func finish(ctx context.Context, t Target, rec *Record, clients []*client) (*Report, *Record, error) {
	for _, c := range clients {
		c.d.(*network).calm = true
	}
	for _, c := range clients {
		if err := c.settle(ctx); err != nil {
			return nil, rec, err
		}
	}
	for _, c := range clients {
		if err := c.d.(*network).late(ctx, true); err != nil {
			return nil, rec, err
		}
	}
	for _, c := range clients {
		if err := c.converge(ctx); err != nil {
			return nil, rec, err
		}
	}
	d, err := t.Open(apitest.Grant{Actor: api.Actor{User: "usr_0", Name: "User 0", Label: "checker"}})
	if err != nil {
		return nil, rec, err
	}
	report, err := Check(ctx, d, rec)
	return report, rec, err
}

// Simulate runs all clients on one goroutine, so a seed always gives the same run.
func Simulate(ctx context.Context, t Target, p Plan) (*Report, *Record, error) {
	rec, clients, err := start(t, p)
	if err != nil {
		return nil, nil, err
	}
	rng := rand.New(rand.NewPCG(p.Seed, 1))
	for range p.Steps {
		if rng.IntN(100) == 0 {
			rec.note("the server is killed")
			if err := t.Crash(); err != nil {
				return nil, rec, err
			}
		}
		clients[rng.IntN(len(clients))].step(ctx)
	}
	return finish(ctx, t, rec, clients)
}

// Storm runs every client on its own goroutine against a real server. The seed
// fixes what each client tries and when things break, not how calls interleave.
func Storm(ctx context.Context, t Target, p Plan) (*Report, *Record, error) {
	rec, clients, err := start(t, p)
	if err != nil {
		return nil, nil, err
	}
	run, stop := context.WithTimeout(ctx, p.Duration)
	defer stop()
	var wg sync.WaitGroup
	for _, c := range clients {
		wg.Go(func() {
			for run.Err() == nil {
				c.step(ctx)
				pause(run, time.Duration(c.rng.IntN(20))*time.Millisecond)
			}
		})
	}
	faults := []Fault{{Name: "the server is killed", Every: 5 * time.Second, Break: t.Crash}}
	if p.Faults != nil {
		faults = append(faults, p.Faults(p.Seed)...)
	}
	broken := make([]error, len(faults))
	for i, f := range faults {
		rng := rand.New(rand.NewPCG(p.Seed, uint64(2000+i)))
		wg.Go(func() {
			for {
				pause(run, f.Every/2+time.Duration(rng.Int64N(int64(f.Every))))
				if run.Err() != nil {
					return
				}
				rec.note("%s", f.Name)
				err := f.Break()
				if f.Heal != nil {
					pause(run, time.Duration(100+rng.IntN(2500))*time.Millisecond)
					err = errors.Join(err, f.Heal())
					rec.note("%s: over", f.Name)
				}
				if err != nil {
					broken[i] = fmt.Errorf("%s: %w", f.Name, err)
					stop()
					return
				}
			}
		})
	}
	wg.Wait()
	if err := errors.Join(broken...); err != nil {
		return nil, rec, err
	}
	return finish(ctx, t, rec, clients)
}

func pause(ctx context.Context, d time.Duration) {
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
}
