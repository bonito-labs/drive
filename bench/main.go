//go:build unix

// Bench measures a drive through api.Drive and compares two measurements.
//
//	go run ./bench [-target mem|serve|URL] [-server PATH] [-only name,...] [-quick] [-o file.json]
//	go run ./bench compare [-threshold 150] [-any-machine] old.json new.json
//	go run ./bench get file.json scenario metric|params field
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/test/harness"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	harness.Cleanup()
	os.Exit(status)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "compare" {
		return compareCommand(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "get" {
		return getCommand(args[1:], stdout, stderr)
	}
	flags := flag.NewFlagSet("bench", flag.ContinueOnError)
	flags.SetOutput(stderr)
	targetName := flags.String("target", "mem", "mem, serve (starts a throwaway server) or the URL of a server, with BONITO_TOKEN set")
	built := flags.String("server", "", "measure this built bonito instead of one made from the code here; implies -target serve")
	only := flags.String("only", "", "comma separated scenarios or prefixes: "+strings.Join(names(), " "))
	quick := flags.Bool("quick", false, "small sizes and short runs")
	out := flags.String("o", "", "write the JSON here instead of standard output")
	streams := flags.Int("streams", 0, "open watch streams in fanout (default 1000)")
	seed := flags.Uint64("seed", 1, "seed of the generated data")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "bench: unexpected %q\n", flags.Arg(0))
		return 2
	}
	if *streams < 0 {
		fmt.Fprintln(stderr, "bench: -streams must be non-negative")
		return 2
	}
	picked, err := pick(*only)
	if err != nil {
		fmt.Fprintln(stderr, "bench:", err)
		return 2
	}
	if *built != "" {
		if *targetName != "mem" && *targetName != "serve" {
			fmt.Fprintln(stderr, "bench: -server starts a server of its own, so leave -target out")
			return 2
		}
		*targetName = "serve"
	}
	target, err := openTarget(ctx, *targetName, *built)
	if err != nil {
		fmt.Fprintln(stderr, "bench:", err)
		return 2
	}
	defer func() {
		if err := target.close(); err != nil {
			fmt.Fprintln(stderr, "bench:", err)
		}
	}()

	report := newReport(ctx, *targetName, *quick)
	if *built != "" {
		out, err := exec.CommandContext(ctx, *built, "version").Output()
		if err != nil {
			fmt.Fprintf(stderr, "bench: %s version: %v\n", *built, err)
			return 2
		}
		report.Commit, report.Dirty = strings.TrimSpace(string(out)), false
	}
	failed := false
	for _, s := range picked {
		if ctx.Err() != nil {
			break
		}
		env := &env{ctx: ctx, target: target, quick: *quick, mem: *targetName == "mem", seed: *seed, streams: *streams}
		result := &Result{Name: s.name, Params: map[string]any{}, Metrics: map[string]Metric{}}
		start := time.Now()
		result.Load = []float64{loadAverage(ctx)}
		if err := s.run(env, result); err != nil {
			result.Error = err.Error()
			failed = true
		}
		result.Load = append(result.Load, loadAverage(context.WithoutCancel(ctx)))
		env.done()
		report.Scenarios = append(report.Scenarios, result)
		fmt.Fprintf(stderr, "%-14s %6.1fs %s\n", s.name, time.Since(start).Seconds(), result.summary())
	}
	if err := report.write(*out, stdout); err != nil {
		fmt.Fprintln(stderr, "bench:", err)
		return 1
	}
	if failed || errors.Is(ctx.Err(), context.Canceled) {
		return 1
	}
	return 0
}

func names() []string {
	var all []string
	for _, s := range scenarios {
		all = append(all, s.name)
	}
	return all
}

func pick(only string) ([]scenario, error) {
	if only == "" {
		return scenarios, nil
	}
	var picked []scenario
	for want := range strings.SplitSeq(only, ",") {
		found := false
		for _, s := range scenarios {
			if s.name == want || strings.HasPrefix(s.name, want+"-") {
				found = true
				if !slices.ContainsFunc(picked, func(p scenario) bool { return p.name == s.name }) {
					picked = append(picked, s)
				}
			}
		}
		if !found {
			return nil, fmt.Errorf("there is no scenario %q. There are: %s", want, strings.Join(names(), " "))
		}
	}
	return picked, nil
}
