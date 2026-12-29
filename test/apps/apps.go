//go:build unix

package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"text/tabwriter"
	"time"
)

// Options says what is known about the folder under test.
type Options struct {
	// Cannot names checks the folder is known to fail, each with the reason
	// that is printed instead of running it.
	Cannot map[string]string
	// Reopen closes and opens the folder again, such as by unmounting it. It
	// runs once, after which every passed check compares its files again.
	Reopen func(context.Context) error
	// Baseline is the JSON of an earlier run to compare times with.
	Baseline string
	// JSON is where to write the results.
	JSON string
	// Finder also copies with the Finder through osascript.
	Finder bool
	// Only runs the checks with these names.
	Only []string
	// Scale stretches every time limit.
	Scale float64
}

// Result is one row of the table.
type Result struct {
	Check   string   `json:"check"`
	Result  string   `json:"result"` // pass, fail or skip
	Seconds float64  `json:"seconds"`
	Message string   `json:"message,omitempty"`
	Notes   []string `json:"notes,omitempty"`
}

// Report is what Options.JSON holds.
type Report struct {
	Dir      string    `json:"dir"`
	OS       string    `json:"os"`
	Date     time.Time `json:"date"`
	Reopened bool      `json:"reopened"`
	Checks   []Result  `json:"checks"`
}

// Count is how many rows have the result.
func (r Report) Count(result string) int {
	n := 0
	for _, c := range r.Checks {
		if c.Result == result {
			n++
		}
	}
	return n
}

// Environment of a helper process.
const (
	envCheck  = "BONITO_APPS_CHECK"
	envPhase  = "BONITO_APPS_PHASE"
	envRoot   = "BONITO_APPS_ROOT"
	envWork   = "BONITO_APPS_SCRATCH"
	envFinder = "BONITO_APPS_FINDER"
)

type runner struct {
	root    string // the folder made inside the folder under test
	scratch string // local disk, never in the folder under test
	opt     Options
	dead    string // why the folder stopped answering
}

// Run checks that dir behaves like a normal disk. Everything that touches dir
// runs in a helper process with a time limit, so a hung mount fails the test
// instead of hanging it.
func Run(t *testing.T, dir string, opt Options) Report {
	t.Helper()
	dir, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	for name := range opt.Cannot {
		if find(name) == nil {
			t.Errorf("Options.Cannot names %q, which is not a check", name)
		}
	}
	scratch, err := os.MkdirTemp("", "bonito-apps-scratch-")
	if err != nil {
		t.Fatal(err)
	}
	if scratch, err = filepath.EvalSymlinks(scratch); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(scratch) })
	if opt.Scale <= 0 {
		opt.Scale = 1
	}
	r := &runner{
		root:    filepath.Join(dir, fmt.Sprintf("bonito-apps-%d-%d", os.Getpid(), time.Now().UnixNano()%1e9)),
		scratch: scratch, opt: opt,
	}
	if s := r.helper("@setup", "work", 30*time.Second); s.Status != "pass" {
		t.Fatalf("cannot use %s: %s", dir, s.Message)
	}
	t.Cleanup(func() {
		if r.dead != "" {
			t.Logf("left %s: the folder stopped answering", r.root)
		} else if s := r.helper("@cleanup", "work", 3*time.Minute); s.Status != "pass" {
			t.Errorf("cannot remove %s: %s", r.root, s.Message)
		}
	})

	report := Report{Dir: dir, OS: runtime.GOOS, Date: time.Now().UTC()}
	for _, c := range checks() {
		if len(opt.Only) > 0 && !slices.Contains(opt.Only, c.name) {
			continue
		}
		row := Result{Check: c.name}
		t.Run(c.name, func(t *testing.T) {
			switch reason, known := opt.Cannot[c.name]; {
			case known:
				row.Result, row.Message = "skip", "known: "+reason
			case r.dead != "":
				row.Result, row.Message = "fail", "not run: "+r.dead
			default:
				r.check(c, &row)
			}
			for _, note := range row.Notes {
				t.Log("note:", note)
			}
			switch row.Result {
			case "fail":
				t.Error(row.Message)
			case "skip":
				t.Skip(row.Message)
			}
		})
		if row.Result != "" {
			report.Checks = append(report.Checks, row)
		}
	}

	if opt.Reopen != nil && r.dead == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		err := opt.Reopen(ctx)
		cancel()
		if err != nil {
			t.Errorf("reopen: %v", err)
		} else {
			report.Reopened = true
			for i := range report.Checks {
				row := &report.Checks[i]
				if row.Result != "pass" {
					continue
				}
				c := find(row.Check)
				t.Run("after-reopen/"+row.Check, func(t *testing.T) {
					if r.dead != "" {
						row.Result, row.Message = "fail", "after reopen: not run: "+r.dead
						t.Fatal(row.Message)
					}
					s := r.helper(c.name, "verify", r.limit(c))
					row.Seconds += s.seconds
					if s.Status != "pass" {
						row.Result, row.Message = "fail", "after reopen: "+s.Message
						t.Error(row.Message)
					}
				})
			}
		}
	}

	r.table(t, report)
	if opt.JSON != "" {
		data, err := json.MarshalIndent(report, "", "  ")
		if err == nil {
			err = os.WriteFile(opt.JSON, append(data, '\n'), 0o644)
		}
		if err != nil {
			t.Error(err)
		}
	}
	return report
}

func (r *runner) limit(c *check) time.Duration {
	return time.Duration(float64(c.limit) * r.opt.Scale)
}

func (r *runner) check(c *check, row *Result) {
	s := r.helper(c.name, "work", r.limit(c))
	row.Result, row.Message, row.Notes, row.Seconds = s.Status, s.Message, s.Notes, s.seconds
	if s.Status != "pass" {
		return
	}
	v := r.helper(c.name, "verify", r.limit(c))
	row.Seconds += v.seconds
	if v.Status != "pass" {
		row.Result, row.Message = "fail", "a second process sees something else: "+v.Message
	}
}

// helper runs one phase of one check in its own process group.
func (r *runner) helper(name, phase string, limit time.Duration) state {
	work := filepath.Join(r.scratch, strings.TrimPrefix(name, "@"))
	logPath := filepath.Join(work, phase+".log")
	failed := func(format string, args ...any) state {
		return state{Status: "fail", Message: fmt.Sprintf(format, args...)}
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		return failed("%v", err)
	}
	log, err := os.Create(logPath)
	if err != nil {
		return failed("%v", err)
	}
	defer log.Close()
	self, err := os.Executable()
	if err != nil {
		return failed("%v", err)
	}
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), envCheck+"="+name, envPhase+"="+phase, envRoot+"="+r.root, envWork+"="+work)
	if r.opt.Finder {
		cmd.Env = append(cmd.Env, envFinder+"=1")
	}
	// A file, not a pipe: a stuck grandchild cannot then hold up Wait.
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	os.Remove(filepath.Join(work, phase+".json"))
	begin := time.Now()
	if err := cmd.Start(); err != nil {
		return failed("%v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timedOut := false
	select {
	case err = <-done:
	case <-time.After(limit):
		timedOut = true
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		select {
		case err = <-done:
		case <-time.After(5 * time.Second):
			r.dead = fmt.Sprintf("a process of %q is stuck in the kernel and cannot be killed", name)
		}
	}
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	seconds := time.Since(begin).Seconds()

	var s state
	if timedOut {
		s = failed("no answer within %s; %s", limit, lastLines(logPath, 6))
		if r.dead != "" {
			s.Message += "; " + r.dead
		} else if name != "@probe" {
			if p := r.helper("@probe", "work", 15*time.Second); p.Status != "pass" {
				r.dead = fmt.Sprintf("the folder stopped answering during %q", name)
			}
		}
	} else if data, readErr := os.ReadFile(filepath.Join(work, phase+".json")); readErr != nil || json.Unmarshal(data, &s) != nil {
		s = failed("the helper process died (%v): %s", errors.Join(err, readErr), lastLines(logPath, 12))
	}
	s.seconds = seconds
	return s
}

func lastLines(path string, n int) string {
	data, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func (r *runner) table(t *testing.T, report Report) {
	base := map[string]float64{}
	if r.opt.Baseline != "" {
		var old Report
		data, err := os.ReadFile(r.opt.Baseline)
		if err == nil {
			err = json.Unmarshal(data, &old)
		}
		if err != nil {
			t.Errorf("baseline: %v", err)
		}
		for _, c := range old.Checks {
			if c.Result == "pass" {
				base[c.Check] = c.Seconds
			}
		}
	}
	var out strings.Builder
	w := tabwriter.NewWriter(&out, 0, 8, 2, ' ', 0)
	fmt.Fprintln(w, "check\tresult\tseconds\tagainst control\t")
	total := 0.0
	for _, c := range report.Checks {
		total += c.Seconds
		slow := ""
		if was := base[c.Check]; was > 0 && c.Result == "pass" {
			slow = fmt.Sprintf("%.1fx", c.Seconds/was)
			if c.Seconds > 3*was && c.Seconds-was > 1 {
				slow += " SLOW"
			}
		}
		why := ""
		if c.Result != "pass" {
			why, _, _ = strings.Cut(c.Message, "\n")
		}
		fmt.Fprintf(w, "%s\t%s\t%.2f\t%s\t%s\n", c.Check, c.Result, c.Seconds, slow, why)
	}
	w.Flush()
	t.Logf("\n%s%d passed, %d failed, %d skipped in %.1f s", out.String(), report.Count("pass"), report.Count("fail"), report.Count("skip"), total)
}
