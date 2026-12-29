package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"text/tabwriter"
)

func readResults(path string) ([]result, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []result
	in := bufio.NewScanner(f)
	in.Buffer(nil, 16<<20)
	for line := 1; in.Scan(); line++ {
		var r result
		if err := json.Unmarshal(in.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("%s line %d: %w", path, line, err)
		}
		out = append(out, r)
	}
	return out, in.Err()
}

func median(list []result, of func(result) float64) string {
	var v []float64
	for _, r := range list {
		if n := of(r); n > 0 {
			v = append(v, n)
		}
	}
	if len(v) == 0 {
		return "-"
	}
	slices.Sort(v)
	return fmt.Sprintf("%.0f", (v[(len(v)-1)/2]+v[len(v)/2])/2)
}

func summarize(path string, to io.Writer) error {
	all, err := readResults(path)
	if err != nil {
		return err
	}
	// Runs that a sign-in or a limit stopped say nothing about the task.
	ran := slices.DeleteFunc(slices.Clone(all), func(r result) bool { return r.Blocked })
	way := func(r result) string { return r.Agent + " " + r.Way }
	slices.SortStableFunc(ran, func(a, b result) int {
		return cmp.Or(cmp.Compare(way(a), way(b)), cmp.Compare(a.Task, b.Task))
	})
	w := tabwriter.NewWriter(to, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "agent way\ttask\tok\tturns\tcalls\tin\tcached\tout\tsec\twrong\tusd")
	row := func(name, task string, list []result) {
		ok, wrong, cost := 0, 0, 0.0
		for _, r := range list {
			if r.OK {
				ok++
			}
			for _, c := range r.Calls {
				if c.Error {
					wrong++
				}
			}
			cost += r.Cost
		}
		fmt.Fprintf(w, "%s\t%s\t%d/%d\t%s\t%s\t%s\t%s\t%s\t%s\t%d\t%.2f\n", name, task, ok, len(list),
			median(list, func(r result) float64 { return float64(r.Turns) }),
			median(list, func(r result) float64 { return float64(len(r.Calls)) }),
			median(list, func(r result) float64 { return float64(r.Input) }),
			median(list, func(r result) float64 { return float64(r.Cached) }),
			median(list, func(r result) float64 { return float64(r.Output) }),
			median(list, func(r result) float64 { return r.Seconds }), wrong, cost)
	}
	var totals [][]result
	for i := 0; i < len(ran); {
		j := i
		for j < len(ran) && way(ran[j]) == way(ran[i]) {
			j++
		}
		group := ran[i:j]
		for k := 0; k < len(group); {
			l := k
			for l < len(group) && group[l].Task == group[k].Task {
				l++
			}
			row(way(group[k]), group[k].Task, group[k:l])
			k = l
		}
		totals = append(totals, group)
		i = j
	}
	for _, group := range totals {
		row(way(group[0]), "TOTAL", group)
	}
	row("all", "TOTAL", ran)
	if n := len(all) - len(ran); n > 0 {
		fmt.Fprintf(w, "%d runs stopped by a sign-in or a limit are left out\n", n)
	}
	return w.Flush()
}
