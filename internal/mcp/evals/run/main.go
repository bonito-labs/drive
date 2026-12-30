// Command run has a real coding agent do the tasks of package evals on a drive
// and records how it went.
//
//	go run ./internal/mcp/evals/run -agent claude -way mcp -out results.jsonl
//	go run ./internal/mcp/evals/run -summary results.jsonl
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/internal/mcp/evals"
)

type list []string

func (l *list) String() string { return strings.Join(*l, ",") }

func (l *list) Set(s string) error {
	*l = append(*l, strings.Split(s, ",")...)
	return nil
}

type config struct {
	agent, way, model, bin, keep, out, program string
	runs, parallel                             int
	timeout                                    time.Duration
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, argv []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	var c config
	var names list
	fs.StringVar(&c.agent, "agent", "claude", "claude or codex")
	fs.StringVar(&c.way, "way", "mcp", "mcp, mount or files")
	fs.Var(&names, "task", "`name` of a task; repeat or separate with commas (default: all that fit the way)")
	fs.IntVar(&c.runs, "runs", 1, "times to run each task")
	fs.IntVar(&c.parallel, "parallel", 2, "runs at once, at most 3")
	fs.StringVar(&c.out, "out", "results.jsonl", "file the results are added to")
	fs.StringVar(&c.keep, "keep", "", "folder to keep transcripts in")
	fs.StringVar(&c.bin, "bin", "", "bonito program, needed for -way mount")
	fs.StringVar(&c.model, "model", "", "model (default: claude-sonnet-5-6 for claude, gpt-6.3-astra for codex)")
	fs.DurationVar(&c.timeout, "timeout", 10*time.Minute, "time limit of one run")
	summary := fs.String("summary", "", "print a table of this results file and stop")
	if err := fs.Parse(argv); err != nil {
		return err
	}
	if *summary != "" {
		return summarize(*summary, stdout)
	}
	models := map[string]string{"claude": "claude-sonnet-5-6", "codex": "gpt-6.3-astra"}
	switch {
	case models[c.agent] == "":
		return errors.New("-agent is claude or codex")
	case !slices.Contains([]string{"mcp", "mount", "files"}, c.way):
		return errors.New("-way is mcp, mount or files")
	case c.way == "mount" && c.bin == "":
		return errors.New("-way mount needs -bin, the path of a bonito program")
	case c.runs < 1 || c.parallel < 1 || c.parallel > 3:
		return errors.New("-runs is at least 1 and -parallel is 1 to 3")
	}
	if c.model == "" {
		c.model = models[c.agent]
	}
	c.program = c.agent
	var err error
	for _, p := range []*string{&c.bin, &c.keep} {
		if *p != "" {
			if *p, err = filepath.Abs(*p); err != nil {
				return err
			}
		}
	}
	if c.keep != "" {
		if err := os.MkdirAll(c.keep, 0o700); err != nil {
			return err
		}
	}
	tasks, err := pick(names, c.way)
	if err != nil {
		return err
	}
	out, err := os.OpenFile(c.out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	return runAll(ctx, c, tasks, out, stdout)
}

func pick(names []string, way string) ([]evals.Task, error) {
	var out []evals.Task
	for _, t := range evals.Tasks {
		named := slices.Contains(names, t.Name)
		if len(names) > 0 && !named {
			continue
		}
		if way == "files" && t.Needs != "" {
			if named {
				return nil, fmt.Errorf("%s needs %s, which a plain folder does not have", t.Name, t.Needs)
			}
			continue
		}
		out = append(out, t)
	}
	for _, n := range names {
		if !slices.ContainsFunc(evals.Tasks, func(t evals.Task) bool { return t.Name == n }) {
			var all []string
			for _, t := range evals.Tasks {
				all = append(all, t.Name)
			}
			return nil, fmt.Errorf("there is no task %s; there are %s", n, strings.Join(all, ", "))
		}
	}
	return out, nil
}

func runAll(ctx context.Context, c config, tasks []evals.Task, out io.Writer, stdout io.Writer) error {
	return schedule(ctx, c, tasks, out, stdout, func(t evals.Task, n int) result {
		return one(ctx, c, t, n)
	})
}

func schedule(ctx context.Context, c config, tasks []evals.Task, out, stdout io.Writer, runOne func(evals.Task, int) result) error {
	var mu sync.Mutex
	var blocked error
	var errs []error
	var wg sync.WaitGroup
	slots := make(chan struct{}, c.parallel)
submit:
	for n := range c.runs {
		for _, t := range tasks {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				break submit
			}
			// A run may have been blocked or canceled while we waited for a slot.
			mu.Lock()
			stop := blocked != nil || ctx.Err() != nil
			mu.Unlock()
			if stop {
				<-slots
				break submit
			}
			wg.Go(func() {
				defer func() { <-slots }()
				r := runOne(t, n+1)
				if ctx.Err() != nil {
					return // a run cut short says nothing about the agent
				}
				line, err := json.Marshal(r)
				mu.Lock()
				defer mu.Unlock()
				if err == nil {
					_, err = out.Write(append(line, '\n'))
				}
				errs = append(errs, err)
				if r.Blocked {
					blocked = fmt.Errorf("stopped: %s cannot be used now: %s", c.agent, r.Why)
				}
				word := "ok  "
				if !r.OK {
					word = "FAIL"
				}
				why := r.Why
				if len(r.Served) > 0 && !slices.Equal(r.Served, []string{r.Model}) {
					why = join("answered by "+strings.Join(r.Served, " and "), why)
				}
				fmt.Fprintf(stdout, "%s %s %s %s #%d %.0fs %d calls %s\n", word, r.Agent, r.Way, r.Task, r.Run, r.Seconds, len(r.Calls), why)
			})
		}
	}
	wg.Wait()
	return errors.Join(append(errs, blocked, ctx.Err())...)
}
