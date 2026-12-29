//go:build unix

package chaos

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var (
	total    = flag.Duration("chaos.for", 0, "how long to break a real server; 0 is one short round")
	round    = flag.Duration("chaos.round", time.Minute, "length of one round")
	machines = flag.Int("chaos.clients", 8, "clients in each round")
	fullDisk = flag.Bool("chaos.disk", false, "also fill the server's disk (macOS, or BONITO_CHAOS_DISK)")
)

// TestServerKeepsEveryEdit runs rounds of random work on a real server process
// while it is killed and its network breaks, and checks each round.
func TestServerKeepsEveryEdit(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a real server")
	}
	length, deadline := 10*time.Second, time.Now()
	if *total > 0 {
		length, deadline = *round, deadline.Add(*total)
	}
	for i := uint64(0); i == 0 || time.Now().Before(deadline) && !t.Failed(); i++ {
		serverRound(t, *seed+i, length)
	}
}

func serverRound(t *testing.T, seed uint64, length time.Duration) {
	ctx, cancel := context.WithTimeout(t.Context(), length+5*time.Minute)
	defer cancel()
	target, err := NewProcess(ctx, *fullDisk)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := target.Close(); err != nil {
			t.Error(err)
		}
	}()
	report, rec, err := Storm(ctx, target, Plan{Seed: seed, Clients: *machines, Duration: length, Faults: target.Faults})
	var wrong []string
	if err != nil {
		wrong = append(wrong, err.Error())
	}
	if report != nil {
		t.Logf("seed %d: %s", seed, report)
		wrong = append(wrong, report.Violations...)
	}
	if len(wrong) == 0 {
		return
	}
	t.Errorf("seed %d:\n%s", seed, strings.Join(wrong, "\n"))
	dir, err := os.MkdirTemp("", fmt.Sprintf("bonito-chaos-%d-", seed))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"server.log": target.Logs(), "violations.txt": strings.Join(wrong, "\n")}
	if rec != nil {
		files["trace.txt"] = strings.Join(rec.Trace(), "\n")
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Error(err)
		}
	}
	t.Logf("the trace and the server's log are in %s", dir)
}
