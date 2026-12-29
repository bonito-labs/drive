//go:build unix

package harness

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// tagEnv marks every process started here, so that strays can be found even
// after they leave their process group.
const tagEnv = "BONITO_HARNESS_TAG"

var tag = strconv.Itoa(os.Getpid()) + "-" + rand.Text()[:8]

// The watchdog is the only guard that works when this process is killed: macOS
// has no parent-death signal. Its input closes when this process ends, however
// it ends. Mounts go first, because killing the server under a live network
// mount can hang every process that touches it.
const watchdogScript = `
trap '' INT TERM HUP PIPE
groups=""; homes=""; temps=""; NL='
'
while IFS=' ' read -r op arg; do
	case $op in
	add) groups="$groups $arg" ;;
	del) keep=""; for g in $groups; do [ "$g" = "$arg" ] || keep="$keep $g"; done; groups=$keep ;;
	home) homes="$homes$arg$NL" ;;
	temp) temps="$temps$arg$NL" ;;
	esac
done
table=$(mount)
printf '%s' "$homes" | while IFS= read -r home; do
	[ -n "$home" ] || continue
	printf '%s\n' "$table" | sed -n 's/^.* on \(.*\) (.*$/\1/p; s/^.* on \(.*\) type .*$/\1/p' | while IFS= read -r point; do
		case $point in "$home"/*) umount -f "$point" 2>/dev/null || fusermount -uz "$point" 2>/dev/null ;; esac
	done
done
for g in $groups; do kill -KILL -- "-$g" 2>/dev/null; done
if [ -d /proc/self ]; then
	for e in /proc/[0-9]*/environ; do
		if tr '\0' '\n' <"$e" 2>/dev/null | grep -qxF "$1"; then p=${e%/environ}; kill -KILL "${p#/proc/}" 2>/dev/null; fi
	done
else
	for p in $(ps -axEww -o pid=,command= | grep -F -- "$1" | grep -v grep | awk '{print $1}'); do
		[ "$p" = "$$" ] || kill -KILL "$p" 2>/dev/null
	done
fi
mount=$(mount)
printf '%s' "$temps$homes" | while IFS= read -r dir; do
	[ -n "$dir" ] || continue
	case $mount in *" on $dir/"*) ;; *) rm -rf "$dir" ;; esac
done
`

var watchdog struct {
	sync.Mutex
	in io.WriteCloser
}

func watch(op, arg string) error {
	if strings.ContainsAny(arg, "\n\r") {
		return fmt.Errorf("a path with a line break cannot be guarded: %q", arg)
	}
	watchdog.Lock()
	defer watchdog.Unlock()
	if watchdog.in == nil {
		// The tag is an argument, not an environment variable, so the
		// watchdog never matches its own search.
		cmd := exec.Command("/bin/sh", "-c", watchdogScript, "bonito-watchdog", tagEnv+"="+tag)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		in, err := cmd.StdinPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("start the watchdog: %w", err)
		}
		watchdog.in = in
	}
	_, err := fmt.Fprintf(watchdog.in, "%s %s\n", op, arg)
	return err
}

// Strays lists processes started by this harness that are still running,
// whatever process group they moved to. A non-empty match keeps only those
// whose command line or environment contains it.
func Strays(match string) ([]int, error) {
	marker := tagEnv + "=" + tag
	var pids []int
	if runtime.GOOS == "linux" {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			pid, err := strconv.Atoi(e.Name())
			if err != nil || pid == os.Getpid() {
				continue
			}
			env, err := os.ReadFile("/proc/" + e.Name() + "/environ")
			if err != nil || !bytes.Contains(env, []byte(marker+"\x00")) {
				continue
			}
			line, _ := os.ReadFile("/proc/" + e.Name() + "/cmdline")
			if match == "" || bytes.Contains(env, []byte(match)) || bytes.Contains(line, []byte(match)) {
				pids = append(pids, pid)
			}
		}
		return pids, nil
	}
	output, err := exec.Command("ps", "-axEww", "-o", "pid=,stat=,command=").Output()
	if err != nil {
		return nil, fmt.Errorf("ps: %w", err)
	}
	for line := range strings.Lines(string(output)) {
		fields := strings.Fields(line)
		if len(fields) < 3 || strings.HasPrefix(fields[1], "Z") || !strings.Contains(line, marker) || match != "" && !strings.Contains(line, match) {
			continue
		}
		if pid, err := strconv.Atoi(fields[0]); err == nil && pid != os.Getpid() {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

// killStrays kills what Strays finds and waits for it to go.
func killStrays(match string) error {
	deadline := time.Now().Add(5 * time.Second)
	for {
		pids, err := Strays(match)
		if err != nil || len(pids) == 0 {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("processes %v did not die", pids)
		}
		for _, pid := range pids {
			syscall.Kill(pid, syscall.SIGKILL)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
