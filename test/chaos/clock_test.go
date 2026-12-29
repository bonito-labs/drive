package chaos

import (
	"context"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/server"
)

// clocked is the server in this process, with a clock that jumps both ways
// each time it is stopped and started, and now and then between two calls.
type clocked struct {
	dir   string
	srv   *server.Server
	owner api.Account
	token string
	drive string
	open  []*reopened

	mu   sync.Mutex
	rng  *rand.Rand
	jump time.Duration
}

type reopened struct {
	api.Drive
	token string
}

func (t *clocked) now() time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.rng.IntN(200) == 0 {
		t.leap()
	}
	return time.Now().Add(t.jump)
}

func (t *clocked) leap() {
	t.jump = time.Duration(t.rng.Int64N(int64(80*24*time.Hour))) - 40*24*time.Hour
}

func (t *clocked) start() (err error) {
	if t.srv, err = server.New(server.Config{Data: t.dir, Name: "clock", Now: t.now}); err != nil {
		return err
	}
	if t.token == "" {
		made, err := t.srv.Store.Setup(context.Background(), "User 0", "owner")
		if err != nil {
			return err
		}
		t.token = made.Secret
	}
	if t.owner, err = t.srv.Account(t.token); err != nil {
		return err
	}
	if t.drive == "" {
		info, err := t.owner.CreateDrive(context.Background(), "clock")
		if err != nil {
			return err
		}
		t.drive = info.ID
	}
	for _, d := range t.open {
		if err := t.connect(d); err != nil {
			return err
		}
	}
	return nil
}

func (t *clocked) connect(d *reopened) error {
	account, err := t.srv.Account(d.token)
	if err != nil {
		return err
	}
	d.Drive, err = account.Open(context.Background(), t.drive)
	return err
}

func (t *clocked) Open(g apitest.Grant) (api.Drive, error) {
	req := api.TokenRequest{Label: g.Actor.Label, Kind: g.Actor.Kind}
	if req.Kind == "" {
		req.Kind = api.DeviceToken
	}
	if g.Prefix != "" {
		req.Grants = []api.Grant{{Drive: t.drive, Folder: g.Prefix, Write: !g.ReadOnly}}
	}
	made, err := t.owner.CreateToken(context.Background(), req)
	if err != nil {
		return nil, err
	}
	d := &reopened{token: made.Secret}
	t.open = append(t.open, d)
	return d, t.connect(d)
}

func (t *clocked) Crash() error {
	if err := t.srv.Close(); err != nil {
		return err
	}
	t.mu.Lock()
	t.leap()
	t.mu.Unlock()
	if err := t.start(); err != nil {
		return err
	}
	_, err := t.srv.Store.Clean(context.Background())
	return err
}

func TestClockJumps(t *testing.T) {
	rounds := *seeds
	if rounds == 0 {
		rounds = 6
	}
	if testing.Short() {
		rounds = 1
	}
	for i := range uint64(rounds) {
		target := &clocked{dir: t.TempDir(), rng: rand.New(rand.NewPCG(*seed+i, 7))}
		if err := target.start(); err != nil {
			t.Fatal(err)
		}
		report, _, err := Simulate(t.Context(), target, Plan{Seed: *seed + i, Clients: 6, Steps: *steps})
		if err != nil {
			t.Fatalf("seed %d: %v", *seed+i, err)
		}
		t.Logf("seed %d: %s", *seed+i, report)
		if len(report.Violations) > 0 {
			t.Errorf("seed %d:\n%s", *seed+i, strings.Join(report.Violations, "\n"))
		}
		if err := target.srv.Close(); err != nil {
			t.Error(err)
		}
	}
}
