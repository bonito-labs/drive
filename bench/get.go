//go:build unix

package main

import (
	"fmt"
	"io"
	"strconv"
)

// getCommand prints one number of a report, so that scripts need no JSON tool:
// bench get file.json scenario metric|params field.
func getCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) != 4 {
		fmt.Fprintln(stderr, "usage: bench get file.json scenario metric|params field")
		return 2
	}
	report, err := readReport(args[0])
	if err != nil {
		fmt.Fprintln(stderr, "bench get:", err)
		return 2
	}
	for _, s := range report.Scenarios {
		if s.Name != args[1] {
			continue
		}
		if s.Error != "" {
			fmt.Fprintln(stderr, "bench get:", s.Name, "failed:", s.Error)
			return 1
		}
		var value any
		if args[2] == "params" {
			value = s.Params[args[3]]
		} else if m, ok := s.Metrics[args[2]]; ok {
			fields := map[string]float64{"value": m.Value, "p50": m.P50, "p95": m.P95, "p99": m.P99, "max": m.Max, "samples": float64(m.Samples)}
			if v, ok := fields[args[3]]; ok {
				value = v
			}
		}
		if f, ok := value.(float64); ok {
			fmt.Fprintln(stdout, strconv.FormatFloat(f, 'f', -1, 64))
			return 0
		}
		break
	}
	fmt.Fprintf(stderr, "bench get: no %s %s %s in %s\n", args[1], args[2], args[3], args[0])
	return 2
}
