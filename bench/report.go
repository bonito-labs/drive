//go:build unix

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const schema = 1

// Report is one run of the benchmarks.
type Report struct {
	Schema    int       `json:"schema"`
	Commit    string    `json:"commit"`
	Dirty     bool      `json:"dirty"`
	Time      time.Time `json:"time"`
	Machine   Machine   `json:"machine"`
	Target    string    `json:"target"` // mem, serve or url
	Quick     bool      `json:"quick"`
	Scenarios []*Result `json:"scenarios"`
}

// Machine is what numbers may be compared across: only the same one.
type Machine struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	CPU    string `json:"cpu"`
	Cores  int    `json:"cores"`
	Memory int64  `json:"memory_bytes"`
}

// Result is one scenario.
type Result struct {
	Name    string            `json:"name"`
	Params  map[string]any    `json:"params"`
	Metrics map[string]Metric `json:"metrics"`
	Load    []float64         `json:"load1,omitempty"` // of the machine, before and after
	Error   string            `json:"error,omitempty"`
}

// Metric is either a distribution of samples or a single value.
type Metric struct {
	Unit    string  `json:"unit"`
	Better  string  `json:"better"` // lower, higher, or info for what is not judged
	Samples int     `json:"samples"`
	Value   float64 `json:"value,omitempty"`
	P50     float64 `json:"p50,omitempty"`
	P95     float64 `json:"p95,omitempty"`
	P99     float64 `json:"p99,omitempty"`
	Max     float64 `json:"max,omitempty"`
	Mean    float64 `json:"mean,omitempty"`
}

// quantile is the nearest-rank quantile of sorted samples: the smallest sample
// with at least the share q of all samples at or below it.
func quantile(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	// The margin keeps 0.95*20 from rounding up to the 20th sample.
	rank := int(math.Ceil(q*float64(len(sorted)) - 1e-9))
	return sorted[min(max(rank, 1), len(sorted))-1]
}

func distribution(unit string, samples []float64) Metric {
	sorted := slices.Sorted(slices.Values(samples))
	m := Metric{Unit: unit, Better: "lower", Samples: len(sorted)}
	if len(sorted) == 0 {
		return m
	}
	sum := 0.0
	for _, v := range sorted {
		sum += v
	}
	m.P50, m.P95, m.P99 = quantile(sorted, 0.50), quantile(sorted, 0.95), quantile(sorted, 0.99)
	m.Max, m.Mean = sorted[len(sorted)-1], sum/float64(len(sorted))
	return m
}

func milliseconds(samples []time.Duration) Metric {
	values := make([]float64, len(samples))
	for i, d := range samples {
		values[i] = float64(d) / float64(time.Millisecond)
	}
	return distribution("ms", values)
}

func rate(unit string, value float64, samples int) Metric {
	return Metric{Unit: unit, Better: "higher", Value: value, Samples: samples}
}

func amount(unit string, value float64, samples int) Metric {
	return Metric{Unit: unit, Better: "lower", Value: value, Samples: samples}
}

func info(unit string, value float64) Metric {
	return Metric{Unit: unit, Better: "info", Value: value, Samples: 1}
}

// loadAverage is the one minute load, or -1 where it cannot be read.
func loadAverage(ctx context.Context) float64 {
	var text string
	if data, err := os.ReadFile("/proc/loadavg"); err == nil {
		text = string(data)
	} else {
		out, _ := exec.CommandContext(ctx, "sysctl", "-n", "vm.loadavg").Output()
		text = strings.Trim(string(out), "{ }\n")
	}
	first, _, _ := strings.Cut(text, " ")
	load, err := strconv.ParseFloat(first, 64)
	if err != nil {
		return -1
	}
	return load
}

func (r *Result) summary() string {
	if r.Error != "" {
		return "FAILED: " + r.Error
	}
	var parts []string
	for _, name := range slices.Sorted(maps.Keys(r.Metrics)) {
		m := r.Metrics[name]
		if m.P50 != 0 {
			parts = append(parts, fmt.Sprintf("%s p50=%.3g p95=%.3g p99=%.3g %s", name, m.P50, m.P95, m.P99, m.Unit))
		} else {
			parts = append(parts, fmt.Sprintf("%s=%s %s", name, strconv.FormatFloat(math.Round(m.Value*100)/100, 'f', -1, 64), m.Unit))
		}
	}
	if len(r.Load) == 2 {
		parts = append(parts, fmt.Sprintf("load %.1f to %.1f", r.Load[0], r.Load[1]))
	}
	return strings.Join(parts, "; ")
}

func newReport(ctx context.Context, target string, quick bool) *Report {
	if strings.Contains(target, "://") {
		target = "url"
	}
	r := &Report{Schema: schema, Time: time.Now().UTC(), Target: target, Quick: quick, Machine: thisMachine(ctx)}
	r.Commit, r.Dirty = revision(ctx)
	return r
}

// revision names the code measured. BONITO_COMMIT is for copies without git.
func revision(ctx context.Context) (string, bool) {
	if commit := os.Getenv("BONITO_COMMIT"); commit != "" {
		return commit, strings.HasSuffix(commit, "-dirty")
	}
	head, err := exec.CommandContext(ctx, "git", "rev-parse", "HEAD").Output()
	if err != nil {
		return "unknown", true
	}
	status, err := exec.CommandContext(ctx, "git", "--no-optional-locks", "status", "--porcelain").Output()
	return strings.TrimSpace(string(head)), err != nil || len(status) > 0
}

func thisMachine(ctx context.Context) Machine {
	m := Machine{OS: runtime.GOOS, Arch: runtime.GOARCH, Cores: runtime.NumCPU()}
	sysctl := func(key string) string {
		out, _ := exec.CommandContext(ctx, "sysctl", "-n", key).Output()
		return strings.TrimSpace(string(out))
	}
	field := func(file, key string) string {
		data, _ := os.ReadFile(file)
		for line := range strings.Lines(string(data)) {
			if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == key {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	switch runtime.GOOS {
	case "darwin":
		m.CPU = sysctl("machdep.cpu.brand_string")
		m.Memory, _ = strconv.ParseInt(sysctl("hw.memsize"), 10, 64)
	case "linux":
		m.CPU = field("/proc/cpuinfo", "model name")
		kb, _ := strconv.ParseInt(strings.TrimSuffix(field("/proc/meminfo", "MemTotal"), " kB"), 10, 64)
		m.Memory = kb << 10
	}
	if m.CPU == "" { // Linux names no model on most arm64 machines
		m.CPU = m.Arch
	}
	return m
}

func (r *Report) write(path string, stdout io.Writer) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if path == "" {
		_, err = stdout.Write(data)
		return err
	}
	return os.WriteFile(path, data, 0o644)
}
