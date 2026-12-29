//go:build unix

package harness

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// output collects what a process printed while it runs.
type output struct {
	mu   sync.Mutex
	data []byte
}

const maxOutput = 4 << 20

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.data = append(o.data, p...)
	if len(o.data) > 2*maxOutput {
		o.data = append(o.data[:0], o.data[len(o.data)-maxOutput:]...)
	}
	return len(p), nil
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return string(o.data)
}

func tail(s string, lines int) string {
	all := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return strings.Join(all, "\n")
}

// Proc is a running command in its own process group.
type Proc struct {
	cmd            *exec.Cmd
	stdout, stderr output
	done           chan struct{}
	err            error
}

func start(bin string, env []string, stdin io.Reader, args []string) (*Proc, error) {
	p := &Proc{cmd: exec.Command(bin, args...), done: make(chan struct{})}
	p.cmd.Env = append(env, tagEnv+"="+tag)
	p.cmd.Stdin, p.cmd.Stdout, p.cmd.Stderr = stdin, &p.stdout, &p.stderr
	p.cmd.SysProcAttr = sysProcAttr()
	// A grandchild that kept the pipes must not keep Wait from returning.
	p.cmd.WaitDelay = 2 * time.Second
	// The watchdog must be running before the child exists.
	if err := watch("start", ""); err != nil {
		return nil, err
	}
	if err := p.cmd.Start(); err != nil {
		return nil, err
	}
	pid := strconv.Itoa(p.cmd.Process.Pid)
	if err := watch("add", pid); err != nil {
		p.Kill()
		return nil, err
	}
	go func() {
		p.err = p.cmd.Wait()
		// Whatever is left of the group dies with its leader.
		syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		watch("del", pid)
		close(p.done)
	}()
	return p, nil
}

// PID is the process id, which is also the process group.
func (p *Proc) PID() int { return p.cmd.Process.Pid }

// Stdout is what the command has printed so far.
func (p *Proc) Stdout() string { return p.stdout.String() }

// Stderr is what the command has printed so far.
func (p *Proc) Stderr() string { return p.stderr.String() }

// Done closes when the process has ended.
func (p *Proc) Done() <-chan struct{} { return p.done }

// Exit is the status after Done: -1 if a signal ended it.
func (p *Proc) Exit() int {
	<-p.done
	return p.cmd.ProcessState.ExitCode()
}

// Signal reaches the whole group.
func (p *Proc) Signal(s syscall.Signal) error {
	select {
	case <-p.done:
		return os.ErrProcessDone
	default:
		return syscall.Kill(-p.cmd.Process.Pid, s)
	}
}

// Kill sends SIGKILL to the group and waits for it.
func (p *Proc) Kill() error {
	if err := p.Signal(syscall.SIGKILL); err != nil && !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH) {
		// The group is gone or going; the wait below decides.
		p.cmd.Process.Kill()
	}
	select {
	case <-p.done:
		return nil
	case <-time.After(10 * time.Second):
		return fmt.Errorf("process %d did not die", p.PID())
	}
}

// Stop asks the group to end and kills it if it has not after grace.
func (p *Proc) Stop(grace time.Duration) error {
	if err := p.Signal(syscall.SIGTERM); errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	select {
	case <-p.done:
		return nil
	case <-time.After(grace):
		return errors.Join(fmt.Errorf("process %d ignored SIGTERM for %s and was killed", p.PID(), grace), p.Kill())
	}
}

// Wait waits for the process to end on its own.
func (p *Proc) Wait(ctx context.Context) error {
	select {
	case <-p.done:
		return p.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Parent death is the watchdog's job. Linux has Pdeathsig, but Go ties it to
// the thread that started the child, which may end long before the process.
func sysProcAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }
