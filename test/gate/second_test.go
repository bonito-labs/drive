//go:build unix

package gate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/test/harness"
)

// paste runs a line in a shell that has a terminal, as pasting it would, and
// answers each question with a name: both homes belong to one user of this Mac,
// so pressing Enter would offer a name the server already has. It prints how
// many questions there were. The offer to start at login comes when all is done,
// so nobody answers it: the terminal is closed instead.
const paste = `
import os, pty, select, signal, sys, time
pid, fd = pty.fork()
if pid == 0:
    os.execv("/bin/sh", ["sh", "-c", sys.argv[1]])
out, asked, seen, offered, end = b"", 0, 0, 0, time.time() + 90
while True:
    if time.time() > end:
        os.killpg(pid, signal.SIGKILL)
        break
    if not select.select([fd], [], [], 0.5)[0]:
        continue
    try:
        data = os.read(fd, 4096)
    except OSError:
        break
    if not data:
        break
    out += data
    tail = out[seen:].rstrip(b" ")
    if tail.endswith(b"when you log in? [Y/n]"):
        offered = 1
        os.close(fd)
        break
    if tail.endswith((b"]:", b"?", b"[y/N]")):
        asked, seen = asked + 1, len(out)
        os.write(fd, b"Second Person\r")
status = os.waitpid(pid, 0)[1]
sys.stdout.write(out.decode(errors="replace"))
print("\nASKED=%d STATUS=%d OFFERED=%d" % (asked, 0 if offered else os.waitstatus_to_exitcode(status), offered))
`

var shared = map[string]string{
	"hello.txt":          "from the first computer\n",
	"notes/plan.md":      "# plan\n",
	"notes/deep/list.md": "- one\n",
}

func TestSecondMachine(t *testing.T) {
	g := start(t)
	first := g.home()
	g.install(first)
	local, err := harness.FreeAddr()
	g.must(err)
	lan, err := harness.FreeAddr()
	g.must(err)
	// Sharing on this computer only: the loopback address stands for the LAN one.
	server, err := first.Start("serve", "--listen", local, "--lan", lan)
	g.must(err)
	g.must(eventually(g.ctx, 20*time.Second, func() error {
		ctx, cancel := context.WithTimeout(g.ctx, 5*time.Second)
		defer cancel()
		_, stderr, exit, err := first.Run(ctx, "ls")
		if err == nil && exit != 0 {
			err = fmt.Errorf("ls: %s; serve said %s", stderr, server.Stderr())
		}
		return err
	}))
	for name, content := range shared {
		_, stderr, exit, err := first.RunInput(g.ctx, strings.NewReader(content), harness.PutArgs(name)...)
		g.must(err)
		if exit != 0 {
			g.Fatalf("put %s: %s", name, stderr)
		}
	}

	for _, kind := range []struct {
		name string
		args []string
	}{{"invite --me", []string{"invite", "--me"}}, {"invite", []string{"invite"}}} {
		ctx, cancel := context.WithTimeout(g.ctx, time.Minute)
		stdout, stderr, exit, err := first.Run(ctx, kind.args...)
		cancel()
		g.must(err)
		if exit != 0 {
			g.broken("%s failed: %s", kind.name, stderr)
			continue
		}
		g.Logf("%s printed:\n%s%s", kind.name, stderr, stdout)
		line := strings.TrimSpace(stdout)
		if !strings.HasPrefix(line, "bonito join '") || strings.Contains(line, "\n") {
			g.broken("%s printed no single command to paste: %q", kind.name, stdout)
			continue
		}

		second := g.home()
		// bonito itself has to be there already: the printed line does not install it.
		g.install(second)
		ctx, cancel = context.WithTimeout(g.ctx, 2*time.Minute)
		out, errOut, exit, err := second.Exec(ctx, "python3", "-I", "-c", paste, line)
		cancel()
		g.must(err)
		g.Logf("pasted into the second computer:\n%s%s", out, errOut)
		asked, status, offered := -1, -1, false
		if i := strings.LastIndex(out, "ASKED="); i >= 0 {
			fields := strings.Fields(out[i:])
			asked, _ = strconv.Atoi(strings.TrimPrefix(fields[0], "ASKED="))
			status, _ = strconv.Atoi(strings.TrimPrefix(fields[1], "STATUS="))
			offered = fields[2] == "OFFERED=1"
		}
		if exit != 0 || status != 0 {
			said := strings.Split(strings.TrimSpace(out[:max(0, strings.LastIndex(out, "ASKED="))]), "\n")
			g.broken("%s: the pasted line failed: %s", kind.name, strings.TrimSpace(said[len(said)-1]))
			continue
		}
		if asked != 0 {
			g.broken("%s: the pasted line asked %d question(s) that had to be answered", kind.name, asked)
		}
		points, err := second.Mounts()
		g.must(err)
		if len(points) == 0 {
			g.broken("%s: the pasted line joined but mounted nothing", kind.name)
			// What it takes beyond that line.
			g.run(second, "mount")
			points, err = second.Mounts()
			g.must(err)
			g.note("%s: a second command, bonito mount, was needed", kind.name)
		}
		if len(points) != 1 {
			g.broken("%s: mounted folders: %v", kind.name, points)
			continue
		}
		var names []string
		for name, content := range shared {
			if err := eventually(g.ctx, 30*time.Second, fileIs(filepath.Join(points[0], name), content)); err != nil {
				g.broken("%s: %v", kind.name, err)
			} else {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		g.note("%s: %d question(s), %d of %d files readable in %s", kind.name, asked, len(names), len(shared),
			strings.TrimPrefix(points[0], second.Dir+string(os.PathSeparator)))
		if offered {
			g.note("%s: then it offers to start at login; the terminal was closed on that and the folder stayed", kind.name)
		}
		g.must(second.Unmount())
	}
	g.note("both computers are homes on one Mac, the server shares on 127.0.0.1, bonito is installed on the second beforehand")
}
