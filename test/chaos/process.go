//go:build unix

package chaos

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	remote "github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/test/harness"
)

// Process is a drive on a real server process. Every client reaches it through
// a network of its own.
type Process struct {
	ctx     context.Context
	server  *harness.Server
	owner   api.Account
	drive   string
	proxies []*harness.Proxy
	volume  string // mount point of a small disk, or empty
	image   string

	// A server that is starting needs its disk, so the two faults take turns.
	mu sync.Mutex
}

// NewProcess starts a server. With smallDisk its data is on a disk that can be filled.
func NewProcess(ctx context.Context, smallDisk bool) (p *Process, err error) {
	p = &Process{ctx: ctx}
	defer func() {
		if err != nil {
			err = errors.Join(err, p.Close())
		}
	}()
	opt := harness.Options{}
	if smallDisk {
		if err = p.makeDisk(); err != nil {
			return p, err
		}
		opt.Data = filepath.Join(p.volume, "data")
	}
	if p.server, err = harness.Start(ctx, opt); err != nil {
		return p, err
	}
	p.owner = remote.New(remote.Config{URL: p.server.URL, Token: p.server.Token})
	return p, p.Fresh("chaos")
}

// Fresh points the target at a new, empty drive.
func (p *Process) Fresh(name string) error {
	info, err := p.owner.CreateDrive(p.ctx, name)
	p.drive = info.ID
	return err
}

func (p *Process) Open(g apitest.Grant) (api.Drive, error) {
	req := api.TokenRequest{Label: g.Actor.Label, Kind: g.Actor.Kind}
	if req.Kind == "" {
		req.Kind = api.DeviceToken
	}
	if g.Prefix != "" {
		req.Grants = []api.Grant{{Drive: p.drive, Folder: g.Prefix, Write: !g.ReadOnly}}
	}
	token, err := p.owner.CreateToken(p.ctx, req)
	if err != nil {
		return nil, fmt.Errorf("make a token for %s: %w", g.Actor.Label, err)
	}
	proxy, err := harness.NewProxy(p.server.URL)
	if err != nil {
		return nil, err
	}
	p.proxies = append(p.proxies, proxy)
	transport := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
		MaxIdleConnsPerHost: 4, ResponseHeaderTimeout: 20 * time.Second,
	}
	// Half of the clients repeat calls themselves, the others leave it to the test.
	patience := time.Duration(-1)
	if len(p.proxies)%2 == 0 {
		patience = 2 * time.Second
	}
	return remote.New(remote.Config{
		URL: proxy.URL, Token: token.Secret, Patience: patience, HTTP: &http.Client{Transport: transport},
	}).Open(p.ctx, p.drive)
}

// Crash kills the server with SIGKILL and starts it on the same data.
func (p *Process) Crash() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.server.Kill(); err != nil {
		return err
	}
	return p.server.Restart(p.ctx)
}

// Faults are the ways to break the network of each client, and the disk.
func (p *Process) Faults(seed uint64) []Fault {
	var faults []Fault
	for i, proxy := range p.proxies {
		rng := rand.New(rand.NewPCG(seed, uint64(5000+i)))
		faults = append(faults, Fault{Name: fmt.Sprintf("the network of c%d breaks", i), Every: 3 * time.Second, Heal: func() error {
			proxy.Heal()
			return nil
		}, Break: func() error {
			switch rng.IntN(5) {
			case 0:
				proxy.Cut()
			case 1:
				proxy.Blackhole()
			case 2:
				proxy.Delay(time.Duration(rng.IntN(400)) * time.Millisecond)
			case 3:
				proxy.CutAfter(harness.FromServer, rng.Int64N(3000))
			default:
				proxy.CutAfter(harness.FromClient, rng.Int64N(200_000))
			}
			return nil
		}})
	}
	if p.volume != "" {
		faults = append(faults, Fault{Name: "the disk fills up", Every: 10 * time.Second, Break: p.fill, Heal: p.empty})
	}
	return faults
}

func (p *Process) ballast() string { return filepath.Join(p.volume, "ballast") }

func (p *Process) fill() error {
	p.mu.Lock()
	f, err := os.Create(p.ballast())
	if err != nil {
		return err
	}
	for size := 1 << 20; size >= 512; size /= 2 {
		block := make([]byte, size)
		for err = nil; err == nil; {
			_, err = f.Write(block)
		}
	}
	f.Close()
	return nil
}

func (p *Process) empty() error {
	defer p.mu.Unlock()
	return os.Remove(p.ballast())
}

func (p *Process) makeDisk() error {
	if dir := os.Getenv(diskEnv); dir != "" {
		return p.useDisk(dir)
	}
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("set %s to a folder on a small disk, such as a tmpfs", diskEnv)
	}
	dir, err := os.MkdirTemp("", "bonito-disk-")
	if err != nil {
		return err
	}
	p.image = filepath.Join(dir, "disk.dmg")
	// macOS refuses to mount on a folder of an external disk, where TMPDIR may be.
	mount, err := os.MkdirTemp("/tmp", "bonito-disk-")
	if err != nil {
		return err
	}
	for _, args := range [][]string{
		{"create", "-quiet", "-size", "600m", "-fs", "APFS", "-volname", "bonito-chaos", p.image},
		{"attach", "-quiet", "-nobrowse", "-mountpoint", mount, p.image},
	} {
		if out, err := exec.CommandContext(p.ctx, "hdiutil", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("hdiutil %s: %w: %s", args[0], err, out)
		}
	}
	p.volume = mount
	return nil
}

const diskEnv = "BONITO_CHAOS_DISK"

func (p *Process) useDisk(dir string) error {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(dir, &fs); err != nil {
		return fmt.Errorf("%s: %w", diskEnv, err)
	}
	// The fault writes until the disk is full, so a large one is surely a mistake.
	if size := uint64(fs.Blocks) * uint64(fs.Bsize); size > 2<<30 {
		return fmt.Errorf("%s: %s is on a disk of %d MiB; use one of at most 2048 MiB", diskEnv, dir, size>>20)
	}
	volume, err := os.MkdirTemp(dir, "bonito-disk-")
	p.volume = volume
	return err
}

// Logs is what the server printed.
func (p *Process) Logs() string { return p.server.Logs() }

// Close stops everything the target started.
func (p *Process) Close() error {
	var errs []error
	for _, proxy := range p.proxies {
		errs = append(errs, proxy.Close())
	}
	if p.server != nil {
		errs = append(errs, p.server.Close())
	}
	if p.volume != "" && p.image == "" {
		return errors.Join(append(errs, os.RemoveAll(p.volume))...)
	}
	if p.volume != "" {
		if out, err := exec.Command("hdiutil", "detach", "-force", "-quiet", p.volume).CombinedOutput(); err != nil {
			return errors.Join(append(errs, fmt.Errorf("the disk at %s is still attached: %w: %s", p.volume, err, out))...)
		}
	}
	if p.image != "" {
		errs = append(errs, os.RemoveAll(filepath.Dir(p.image)))
	}
	if p.volume != "" {
		errs = append(errs, os.Remove(p.volume))
	}
	return errors.Join(errs...)
}
