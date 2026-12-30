package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/mcp/evals"
)

func TestScheduleBlockedAcrossRounds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// A leaked slot used to leave later rounds waiting until the deadline.
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		c := config{agent: "claude", way: "files", runs: 4, parallel: 2}
		tasks := []evals.Task{{Name: "limited"}, {Name: "slow"}, {Name: "queued"}}
		var out, stdout strings.Builder
		err := schedule(ctx, c, tasks, &out, &stdout, func(task evals.Task, n int) result {
			r := result{Agent: c.agent, Way: c.way, Task: task.Name, Run: n}
			switch {
			case task.Name == "limited" && n == 1:
				time.Sleep(time.Second)
				r.Blocked, r.Why = true, "usage limit"
			case task.Name == "slow" && n == 1:
				time.Sleep(2 * time.Second)
				r.OK = true
			default:
				t.Errorf("unexpected run %s #%d", task.Name, n)
			}
			return r
		})
		if err == nil || err.Error() != "stopped: claude cannot be used now: usage limit" {
			t.Fatalf("got %v, want only the limit error", err)
		}
		lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
		if len(lines) != 2 {
			t.Fatalf("results: %q", out.String())
		}
		var limited, slow result
		if err := json.Unmarshal([]byte(lines[0]), &limited); err != nil || limited.Task != "limited" || !limited.Blocked {
			t.Errorf("blocked result: %s, %v", lines[0], err)
		}
		if err := json.Unmarshal([]byte(lines[1]), &slow); err != nil || slow.Task != "slow" || !slow.OK {
			t.Errorf("in-flight result: %s, %v", lines[1], err)
		}
		if !strings.Contains(stdout.String(), "FAIL claude files limited #1") || !strings.Contains(stdout.String(), "claude files slow #1") {
			t.Errorf("progress: %q", stdout.String())
		}
	})
}

func TestScheduleCanceledWhileFull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c := config{runs: 3, parallel: 1}
		tasks := []evals.Task{{Name: "running"}, {Name: "queued"}}
		var out, stdout strings.Builder
		release := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- schedule(ctx, c, tasks, &out, &stdout, func(task evals.Task, n int) result {
				if task.Name != "running" || n != 1 {
					t.Errorf("unexpected run %s #%d", task.Name, n)
				}
				<-release
				return result{}
			})
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		if len(done) != 0 {
			t.Error("scheduler returned before the running task finished")
		}
		close(release)
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want cancellation", err)
		}
		if out.Len() != 0 || stdout.Len() != 0 {
			t.Errorf("reported a canceled run: %q, %q", out.String(), stdout.String())
		}
	})
}
