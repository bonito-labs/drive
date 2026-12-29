//go:build unix

package chaos

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	remote "github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/test/harness"
)

// Mount is a real `bonito mount` of one computer with a home and a network of its own.
type Mount struct {
	ctx   context.Context
	home  *harness.Home
	proxy *harness.Proxy
	proc  *harness.Proc
	drive string
	dir   string
	logs  []string
}

func newMount(ctx context.Context, bin string, server *harness.Server, owner api.Account, drive, label string) (m *Mount, err error) {
	m = &Mount{ctx: ctx, drive: drive}
	defer func() {
		if err != nil {
			err = errors.Join(err, m.Close())
		}
	}()
	token, err := owner.CreateToken(ctx, api.TokenRequest{Label: label, Kind: api.DeviceToken})
	if err != nil {
		return m, err
	}
	if m.proxy, err = harness.NewProxy(server.URL); err != nil {
		return m, err
	}
	if m.home, err = harness.NewHome(bin); err != nil {
		return m, err
	}
	m.home.Setenv(harness.EnvURL, m.proxy.URL)
	m.home.Setenv(harness.EnvToken, token.Secret)
	m.dir = filepath.Join(m.home.Dir, "Drive")
	return m, m.start()
}

func (m *Mount) Dir() string { return m.dir }
func (m *Mount) Cut()        { m.proxy.Cut() }
func (m *Mount) Heal()       { m.proxy.Heal() }

func (m *Mount) on() (bool, error) {
	points, err := m.home.Mounts()
	return slices.Contains(points, m.dir), err
}

func (m *Mount) start() error {
	proc, err := m.home.Start("mount", "--foreground", m.drive, m.dir)
	if err != nil {
		return err
	}
	m.proc = proc
	for deadline := time.Now().Add(60 * time.Second); ; pause(m.ctx, 50*time.Millisecond) {
		select {
		case <-proc.Done():
			return fmt.Errorf("bonito mount ended with %d: %s%s", proc.Exit(), proc.Stdout(), proc.Stderr())
		default:
		}
		// The line is printed once the folder can be used, also when an old mount was in the way.
		if strings.Contains(proc.Stdout(), " in ") {
			on, err := m.on()
			if on || err != nil {
				return err
			}
		}
		if time.Now().After(deadline) || m.ctx.Err() != nil {
			return fmt.Errorf("bonito mount did not show %s within a minute: %s%s", m.dir, proc.Stdout(), proc.Stderr())
		}
	}
}

// Kill ends the mount with SIGKILL and runs the same command again, as a person would.
func (m *Mount) Kill() error {
	if err := m.proc.Kill(); err != nil {
		return err
	}
	m.logs = append(m.logs, m.proc.Stdout()+m.proc.Stderr(), "--- killed\n")
	return m.start()
}

// Logs is what every run of the mount printed.
func (m *Mount) Logs() string { return strings.Join(m.logs, "") + m.proc.Stdout() + m.proc.Stderr() }

// Close unmounts, by force if it has to, and removes the home.
func (m *Mount) Close() error {
	var errs []error
	if m.proxy != nil {
		m.proxy.Heal()
	}
	if m.proc != nil {
		if err := m.proc.Stop(20 * time.Second); err != nil {
			errs = append(errs, err)
		}
	}
	if m.home != nil {
		if on, _ := m.on(); on {
			argv := []string{"umount", "-f", m.dir}
			if runtime.GOOS == "linux" {
				argv = []string{"fusermount3", "-uz", m.dir}
			}
			limit, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if out, err := exec.CommandContext(limit, argv[0], argv[1:]...).CombinedOutput(); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w: %s", strings.Join(argv, " "), err, out))
			}
		}
		errs = append(errs, m.home.Cleanup())
	}
	if m.proxy != nil {
		errs = append(errs, m.proxy.Close())
	}
	return errors.Join(errs...)
}

// Mounts runs people who save files through n mounts of one drive, and checks every line.
func Mounts(ctx context.Context, n int, p Plan) (report *FolderReport, logs string, err error) {
	bin, err := harness.Build(ctx)
	if err != nil {
		return nil, "", err
	}
	server, err := harness.Start(ctx, harness.Options{Bin: bin})
	if err != nil {
		return nil, "", err
	}
	var mounts []*Mount
	defer func() {
		for i, m := range mounts {
			if m.proc != nil {
				logs += fmt.Sprintf("=== mount %d\n%s", i, m.Logs())
			}
			err = errors.Join(err, m.Close())
		}
		logs = "=== server\n" + server.Logs() + logs
		err = errors.Join(err, server.Close())
	}()
	owner := remote.New(remote.Config{URL: server.URL, Token: server.Token})
	info, err := owner.CreateDrive(ctx, "chaos")
	if err != nil {
		return nil, "", err
	}
	d, err := owner.Open(ctx, info.ID)
	if err != nil {
		return nil, "", err
	}
	var folders []Folder
	for i := range n {
		m, err := newMount(ctx, bin, server, owner, "chaos", fmt.Sprintf("p%d", i))
		if err != nil {
			return nil, "", fmt.Errorf("mount %d: %w", i, err)
		}
		mounts, folders = append(mounts, m), append(folders, m)
	}
	report, err = Folders(ctx, folders, d, p)
	if err == nil && len(report.Violations) > 0 {
		for i, m := range mounts {
			stdout, stderr, _, err := m.home.Run(ctx, "status")
			logs += fmt.Sprintf("=== status %d %v\n%s%s", i, err, stdout, stderr)
		}
		logs += "=== what happened\n" + strings.Join(report.Trace, "\n") + "\n"
	}
	return report, logs, err
}

func saveLogs(name, text string) string {
	dir, err := os.MkdirTemp("", "bonito-chaos-"+name+"-")
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "log.txt"), []byte(text), 0o600)
	}
	if err != nil {
		return err.Error()
	}
	return dir
}
