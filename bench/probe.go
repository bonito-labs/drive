//go:build unix

package main

import (
	"context"
	"io/fs"
	"net/http"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/test/harness"
)

// local is a drive whose server runs here, so its process can be watched and
// restarted.
type local interface{ server() *harness.Server }

// serverOf is nil when there is no server process to look at.
func serverOf(d drive) *harness.Server {
	if l, ok := d.(local); ok {
		return l.server()
	}
	return nil
}

func ps(pid int, field string) string {
	out, _ := exec.Command("ps", "-o", field+"=", "-p", strconv.Itoa(pid)).Output()
	return strings.TrimSpace(string(out))
}

// rss is the resident memory of a process in MiB, 0 if it cannot be read.
func rss(pid int) float64 {
	kib, _ := strconv.ParseFloat(ps(pid, "rss"), 64)
	return kib / 1024
}

// cpuTime reads what ps prints, [[days-]hours:]minutes:seconds, in seconds.
func cpuTime(text string) float64 {
	days, rest, found := strings.Cut(text, "-")
	if !found {
		days, rest = "0", text
	}
	total := 0.0
	for part := range strings.SplitSeq(rest, ":") {
		v, _ := strconv.ParseFloat(part, 64)
		total = total*60 + v
	}
	d, _ := strconv.ParseFloat(days, 64)
	return total + d*86400
}

// ownCPU is the CPU time this process has used, in seconds.
func ownCPU() float64 {
	var u syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &u) != nil {
		return 0
	}
	return float64(u.Utime.Nano()+u.Stime.Nano()) / 1e9
}

// usage notes how many cores the client and the server used from now until the
// returned function is called. A client near the machine's cores means the
// numbers are about the client.
func usage(d drive, r *Result) func() {
	s := serverOf(d)
	server := func() float64 {
		if s == nil {
			return 0
		}
		return cpuTime(ps(s.PID(), "time"))
	}
	began, mine, theirs := time.Now(), ownCPU(), server()
	return func() {
		wall := time.Since(began).Seconds()
		r.Metrics["client_cpu"] = info("cores", (ownCPU()-mine)/wall)
		if s != nil {
			r.Metrics["server_cpu"] = info("cores", (server()-theirs)/wall)
		}
	}
}

// settle waits until the server has stopped working in the background, and
// returns when it was last busy and the most memory it held meanwhile.
func settle(ctx context.Context, s *harness.Server) (busyUntil time.Time, peak float64, err error) {
	const step = time.Second
	busyUntil = time.Now()
	before, quiet := cpuTime(ps(s.PID(), "time")), 0
	for quiet < 3 {
		select {
		case <-time.After(step):
		case <-ctx.Done():
			return busyUntil, peak, ctx.Err()
		}
		now := cpuTime(ps(s.PID(), "time"))
		peak = max(peak, rss(s.PID()))
		if now-before < 0.05 {
			quiet++
		} else {
			quiet, busyUntil = 0, time.Now()
		}
		before = now
	}
	return busyUntil, peak, nil
}

// restart stops the server and returns how long a new process took to answer.
// The harness waits a little longer than that, so the answer is timed here.
func restart(ctx context.Context, s *harness.Server) (time.Duration, error) {
	if err := s.Stop(); err != nil {
		return 0, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	answered := make(chan time.Time, 1)
	began := time.Now()
	go func() {
		client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		for ctx.Err() == nil {
			if response, err := client.Get(s.URL + harness.ProbePath); err == nil {
				response.Body.Close()
				answered <- time.Now()
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	if err := s.Restart(ctx); err != nil {
		return 0, err
	}
	select {
	case at := <-answered:
		return at.Sub(began), nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// folderSize is the bytes of the files in a folder, 0 if there is none.
func folderSize(dir string) (total int64) {
	filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			if info, err := e.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}
