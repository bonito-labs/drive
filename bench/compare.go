//go:build unix

package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
)

// floors is the change below which a difference in a unit is noise, however
// large it looks in percent: a 0.02 ms read that takes 0.05 ms is not worse.
var floors = map[string]float64{"ms": 15, "ops/s": 5, "bytes": 64 << 10, "MiB": 16, "s": 2}

// row is one number in both runs.
type row struct {
	name     string
	old, new float64
	unit     string
	change   float64 // percent from old to new, as measured
	worse    bool
}

// Times and rates on a disk that others are using swing this much between two
// runs of one build: medians up to 2.5 times, tails up to 4. Bytes on the wire
// do not swing. On a quiet machine pass a smaller -threshold.
const (
	defaultThreshold = 150
	tail95, tail99   = 3, 4 // times the threshold
	exactThreshold   = 20   // for bytes
)

// numbers picks what a metric can be judged by. A tail needs enough samples to
// be more than its single slowest one, and is allowed more change.
func numbers(m Metric) map[string]float64 {
	if m.P50 == 0 {
		return map[string]float64{"": m.Value}
	}
	out := map[string]float64{"p50": m.P50}
	if m.Samples >= 20 {
		out["p95"] = m.P95
	}
	if m.Samples >= 100 {
		out["p99"] = m.P99
	}
	return out
}

// compare reports every number both runs have. notes are things that could not
// be compared; lost counts scenarios that worked before and fail now.
func compare(before, after *Report, threshold float64) (rows []row, notes []string, lost int) {
	old := map[string]*Result{}
	for _, r := range before.Scenarios {
		old[r.Name] = r
	}
	for _, n := range after.Scenarios {
		o := old[n.Name]
		delete(old, n.Name)
		switch {
		case o == nil:
			notes = append(notes, n.Name+": only in the new run")
			continue
		case o.Error != "":
			notes = append(notes, n.Name+": failed in the old run")
			continue
		case n.Error != "":
			notes = append(notes, n.Name+": now fails: "+n.Error)
			lost++
			continue
		case !sameParams(o.Params, n.Params):
			notes = append(notes, n.Name+": not compared, the parameters differ")
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(o.Metrics)) {
			was := o.Metrics[name]
			if was.Better == "info" {
				continue
			}
			is, ok := n.Metrics[name]
			if !ok || is.Unit != was.Unit {
				notes = append(notes, n.Name+" "+name+": missing from the new run")
				lost++
				continue
			}
			newNumbers := numbers(is)
			oldNumbers := numbers(was)
			for _, q := range slices.Sorted(maps.Keys(oldNumbers)) {
				a := oldNumbers[q]
				b, ok := newNumbers[q]
				if !ok {
					continue
				}
				delta := b - a
				if was.Better == "higher" {
					delta = a - b
				}
				change := 0.0
				switch {
				case a != 0:
					change = delta / math.Abs(a) * 100
				case delta > 0:
					change = math.Inf(1)
				}
				limit := threshold
				if was.Unit == "bytes" {
					limit = min(limit, exactThreshold)
				}
				switch q {
				case "p95":
					limit *= tail95
				case "p99":
					limit *= tail99
				}
				// A rate cannot lose more than all of itself, so the same
				// factor is a smaller percent of it.
				if was.Better == "higher" {
					limit = 100 * limit / (100 + limit)
				}
				rows = append(rows, row{
					name: strings.TrimSpace(n.Name + " " + name + " " + q), old: a, new: b, unit: was.Unit,
					change: 100 * (b - a) / math.Max(math.Abs(a), 1e-9), worse: change > limit && delta > floors[was.Unit],
				})
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(old)) {
		notes = append(notes, name+": not in the new run")
	}
	return rows, notes, lost
}

// sameParams compares through JSON, so that a number read back from a file
// equals the integer it was written from.
func sameParams(a, b map[string]any) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && string(x) == string(y)
}

func readReport(path string) (*Report, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r Report
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if r.Schema != schema {
		return nil, fmt.Errorf("%s has schema %d, this program reads %d", path, r.Schema, schema)
	}
	return &r, nil
}

func meanLoad(r *Report) float64 {
	sum, n := 0.0, 0
	for _, s := range r.Scenarios {
		for _, load := range s.Load {
			sum, n = sum+load, n+1
		}
	}
	return sum / float64(max(n, 1))
}

// compareCommand exits 1 if something got worse and 2 if it cannot tell.
func compareCommand(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("bench compare", flag.ContinueOnError)
	flags.SetOutput(stderr)
	threshold := flags.Float64("threshold", defaultThreshold, "percent by which a time or size may grow, a rate falling by the same factor")
	anyMachine := flags.Bool("any-machine", false, "compare runs from different machines")
	var files []string
	for {
		if err := flags.Parse(args); err != nil {
			return 2
		}
		if flags.NArg() == 0 {
			break
		}
		files, args = append(files, flags.Arg(0)), flags.Args()[1:]
	}
	if len(files) != 2 {
		fmt.Fprintln(stderr, "usage: bench compare [-threshold 150] [-any-machine] old.json new.json")
		return 2
	}
	before, err := readReport(files[0])
	if err == nil {
		var after *Report
		if after, err = readReport(files[1]); err == nil {
			return judge(before, after, *threshold, *anyMachine, stdout, stderr)
		}
	}
	fmt.Fprintln(stderr, "bench compare:", err)
	return 2
}

func judge(before, after *Report, threshold float64, anyMachine bool, stdout, stderr io.Writer) int {
	if before.Machine != after.Machine && !anyMachine {
		fmt.Fprintf(stderr, "bench compare: different machines, pass -any-machine to compare anyway\n  old %+v\n  new %+v\n", before.Machine, after.Machine)
		return 2
	}
	if before.Target != after.Target {
		fmt.Fprintf(stderr, "bench compare: the old run measured %s and the new one %s\n", before.Target, after.Target)
		return 2
	}
	rows, notes, lost := compare(before, after, threshold)
	if a, b := meanLoad(before), meanLoad(after); max(a, b) > 2*min(a, b)+4 {
		notes = append(notes, fmt.Sprintf("the load of the machine was %.0f in the old run and %.0f in the new one: a difference may not be the code", a, b))
	}
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "number\told\tnew\tunit\tchange\t")
	worse := 0
	for _, r := range rows {
		mark := ""
		if r.worse {
			mark, worse = "WORSE", worse+1
		}
		fmt.Fprintf(w, "%s\t%.4g\t%.4g\t%s\t%+.0f%%\t%s\n", r.name, r.old, r.new, r.unit, r.change, mark)
	}
	w.Flush()
	for _, note := range notes {
		fmt.Fprintln(stdout, note)
	}
	switch {
	case worse+lost > 0:
		fmt.Fprintf(stdout, "%d numbers worse by more than %.0f%%, %d lost\n", worse, threshold, lost)
		return 1
	case len(rows) == 0:
		fmt.Fprintln(stderr, "bench compare: the two runs have nothing in common")
		return 2
	}
	fmt.Fprintf(stdout, "nothing worse by more than %.0f%% in %d numbers\n", threshold, len(rows))
	return 0
}
