//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestQuantile(t *testing.T) {
	var hundred []float64
	for i := 1; i <= 100; i++ {
		hundred = append(hundred, float64(i))
	}
	for _, c := range []struct {
		sorted []float64
		q      float64
		want   float64
	}{
		{nil, 0.5, 0},
		{[]float64{7}, 0.99, 7},
		{[]float64{1, 2}, 0.5, 1},
		{[]float64{1, 2, 3}, 0.5, 2},
		{hundred, 0.50, 50},
		{hundred, 0.95, 95},
		{hundred, 0.99, 99},
		{hundred[:20], 0.95, 19},
		{hundred, 0, 1},
		{hundred, 1, 100},
	} {
		if got := quantile(c.sorted, c.q); got != c.want {
			t.Errorf("quantile(%d samples, %v) = %v, want %v", len(c.sorted), c.q, got, c.want)
		}
	}
	m := distribution("ms", []float64{3, 1, 2})
	if m.P50 != 2 || m.Max != 3 || m.Mean != 2 || m.Samples != 3 {
		t.Errorf("distribution of unsorted samples: %+v", m)
	}
}

func report(metrics map[string]Metric) *Report {
	return &Report{
		Schema: schema, Target: "mem", Machine: Machine{OS: "os", Cores: 4},
		Scenarios: []*Result{{Name: "s", Params: map[string]any{"n": 1}, Metrics: metrics}},
	}
}

func TestGetReportFields(t *testing.T) {
	r := report(map[string]Metric{
		"time":  distribution("ms", []float64{1, 2}),
		"zero":  distribution("ms", []float64{0}),
		"empty": distribution("ms", nil),
		"rate":  rate("ops/s", 0, 2),
	})
	r.Scenarios = append([]*Result{nil}, r.Scenarios...)
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "report.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		metric, field, want string
		status              int
	}{
		{"time", "mean", "1.5\n", 0},
		{"time", "samples", "2\n", 0},
		{"time", "value", "", 2},
		{"zero", "p95", "0\n", 0},
		{"empty", "p95", "", 2},
		{"rate", "value", "0\n", 0},
		{"rate", "p95", "", 2},
		{"params", "n", "1\n", 0},
	} {
		var out, diagnostic bytes.Buffer
		status := getCommand([]string{path, "s", c.metric, c.field}, &out, &diagnostic)
		if status != c.status || out.String() != c.want {
			t.Errorf("get %s %s returned %d, %q, want %d, %q (%s)", c.metric, c.field, status, out.String(), c.status, c.want, diagnostic.String())
		}
	}
}

func TestCompare(t *testing.T) {
	latency := func(p50, p95 float64) Metric {
		return Metric{Unit: "ms", Better: "lower", Samples: 50, P50: p50, P95: p95, P99: p95}
	}
	speed := func(v float64) Metric { return rate("ops/s", v, 50) }
	for _, c := range []struct {
		name     string
		old, new Metric
		worse    int
	}{
		{"same", latency(100, 200), latency(100, 200), 0},
		{"within the threshold", latency(100, 200), latency(240, 780), 0},
		{"slower tail", latency(100, 200), latency(100, 1200), 1},
		{"slower", latency(100, 200), latency(400, 1200), 2},
		{"faster", latency(100, 200), latency(10, 20), 0},
		{"tiny numbers", latency(0.02, 0.05), latency(0.09, 0.2), 0},
		{"tiny numbers grown large", latency(0.02, 0.05), latency(30, 60), 2},
		{"less throughput", speed(1000), speed(350), 1},
		{"throughput within the threshold", speed(1000), speed(700), 0},
		{"more throughput", speed(1000), speed(3000), 0},
		{"noise in a low rate", speed(10), speed(5), 0},
		{"more bytes", amount("bytes", 1<<20, 1), amount("bytes", 4<<20, 1), 1},
		{"bytes from nothing", amount("bytes", 0, 1), amount("bytes", 1<<20, 1), 1},
		{"a tail of too few samples", Metric{Unit: "ms", Better: "lower", Samples: 5, P50: 10, P95: 10}, Metric{Unit: "ms", Better: "lower", Samples: 5, P50: 10, P95: 900}, 0},
	} {
		rows, _, lost := compare(report(map[string]Metric{"m": c.old}), report(map[string]Metric{"m": c.new}), defaultThreshold)
		worse := 0
		for _, r := range rows {
			if r.worse {
				worse++
			}
		}
		if worse != c.worse || lost != 0 || len(rows) == 0 {
			t.Errorf("%s: %d worse, %d lost, want %d worse: %+v", c.name, worse, lost, c.worse, rows)
		}
	}
}

func TestCompareWhatCannotBeCompared(t *testing.T) {
	metrics := map[string]Metric{"m": rate("ops/s", 100, 1)}
	write := func(r *Report) string {
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "r.json")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	exit := func(old, new *Report, flags ...string) (int, string) {
		var out bytes.Buffer
		status := compareCommand(append([]string{write(old), write(new)}, flags...), &out, &out)
		return status, out.String()
	}
	if status, out := exit(report(metrics), report(metrics)); status != 0 {
		t.Errorf("the same run twice: %d %s", status, out)
	}
	other := report(metrics)
	other.Machine.Cores = 8
	if status, out := exit(report(metrics), other); status != 2 || !strings.Contains(out, "different machines") {
		t.Errorf("another machine: %d %s", status, out)
	}
	if status, out := exit(report(metrics), other, "-any-machine"); status != 0 {
		t.Errorf("another machine, told to: %d %s", status, out)
	}
	broken := report(nil)
	broken.Scenarios[0].Error = "boom"
	if status, out := exit(report(metrics), broken); status != 1 || !strings.Contains(out, "boom") {
		t.Errorf("a scenario that now fails: %d %s", status, out)
	}
	different := report(metrics)
	different.Scenarios[0].Params["n"] = 2
	if status, out := exit(report(metrics), different); status != 2 || !strings.Contains(out, "parameters differ") {
		t.Errorf("other parameters: %d %s", status, out)
	}
	if status, _ := exit(report(metrics), report(map[string]Metric{"m": rate("ops/s", 50, 1)}), "-threshold", "160"); status != 0 {
		t.Errorf("a loss under the given threshold failed: %d", status)
	}
}

func TestCorpusIsDeterministic(t *testing.T) {
	a, err := generate(t.TempDir(), 5, 60, 60<<10)
	if err != nil {
		t.Fatal(err)
	}
	b, err := generate(t.TempDir(), 5, 60, 60<<10)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 60 {
		x, errX := os.ReadFile(filepath.Join(a.dir, "files", corpusPath(i)))
		y, errY := os.ReadFile(filepath.Join(b.dir, "files", corpusPath(i)))
		if errX != nil || errY != nil || !bytes.Equal(x, y) {
			t.Fatalf("file %d differs: %v %v", i, errX, errY)
		}
	}
}

func TestInfoIsNotJudged(t *testing.T) {
	old := report(map[string]Metric{"client_cpu": info("cores", 1), "rss": amount("MiB", 40, 1)})
	now := report(map[string]Metric{"client_cpu": info("cores", 9), "rss": amount("MiB", 52, 1)})
	rows, _, lost := compare(old, now, defaultThreshold)
	if len(rows) != 1 || rows[0].worse || lost != 0 {
		t.Errorf("cpu was judged, or 12 MiB of memory was: %+v", rows)
	}
}

// Watch skips to the newest seq, so a commit is announced by the first receipt
// at or after it, never by an earlier one.
func TestDeliveryIsMatchedToItsCommit(t *testing.T) {
	at := func(s int) time.Time { return time.Unix(int64(s), 0) }
	receipts := []receipt{{2, at(1)}, {5, at(2)}, {6, at(3)}}
	for seq, want := range map[int64]time.Time{1: at(1), 2: at(1), 3: at(2), 5: at(2), 6: at(3)} {
		if got, ok := firstAt(receipts, seq); !ok || got != want {
			t.Errorf("seq %d: %v %v, want %v", seq, got, ok, want)
		}
	}
	if _, ok := firstAt(receipts, 7); ok {
		t.Error("a commit that was never announced counts as delivered")
	}
}

func TestStraddleNeedsTwoBlocks(t *testing.T) {
	at := straddle(3, 1<<20)
	if at/api.BlockSize != 3 || (at+1<<20-1)/api.BlockSize != 4 {
		t.Errorf("a read at %d stays in one block", at)
	}
}

func TestCPUTime(t *testing.T) {
	for text, want := range map[string]float64{"0:00.25": 0.25, "3:05.50": 185.5, "01:02:03": 3723, "2-00:00:01": 172801, "": 0} {
		if got := cpuTime(text); got != want {
			t.Errorf("cpuTime(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestCorpusHoldsWhatItPromises(t *testing.T) {
	c, err := generate(t.TempDir(), 5, 600, 600<<10)
	if err != nil {
		t.Fatal(err)
	}
	var all []byte
	for i := range c.Files {
		data, err := os.ReadFile(filepath.Join(c.dir, "files", corpusPath(i)))
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, data...)
	}
	for _, q := range c.Queries {
		pattern := q.Pattern
		if q.IgnoreCase {
			pattern = "(?i)" + pattern
		} else if q.Name != "regex" {
			pattern = regexp.QuoteMeta(pattern)
		}
		if got := len(regexp.MustCompile(pattern).FindAll(all, -1)); got != q.Matches {
			t.Errorf("%s: %d in the files, %d promised", q.Name, got, q.Matches)
		}
	}
}

// The restarts and the look at the server's process only happen against a real
// server, so those paths run here too.
func TestScenariosOnServe(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a server")
	}
	var out, progress bytes.Buffer
	if status := run(t.Context(), []string{"-target", "serve", "-quick", "-streams", "20", "-only", "watch,fanout,list,range,grep"}, &out, &progress); status != 0 {
		t.Fatalf("exit %d: %s", status, progress.String())
	}
	var r Report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ scenario, metric string }{
		{"fanout", "server_rss"}, {"fanout", "open"}, {"list", "start"}, {"list", "rss_rest"}, {"range", "cold_wire"},
		{"grep", "first_after_restart"}, {"grep", "rare_writing"}, {"grep", "after_commit_writing"},
	} {
		found := false
		for _, s := range r.Scenarios {
			if s.Name == want.scenario {
				_, found = s.Metrics[want.metric]
			}
		}
		if !found {
			t.Errorf("%s has no %s", want.scenario, want.metric)
		}
	}
}

// Every scenario runs end to end at the smallest size, and checks its own
// results against what it wrote.
func TestScenariosOnMem(t *testing.T) {
	if testing.Short() {
		t.Skip("takes about half a minute")
	}
	var out bytes.Buffer
	if status := run(t.Context(), []string{"-quick", "-streams", "20"}, &out, io.Discard); status != 0 {
		t.Fatalf("exit %d: %s", status, out.String())
	}
	var r Report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if len(r.Scenarios) != len(scenarios) || r.Machine.Cores == 0 || r.Machine.CPU == "" || r.Machine.Memory == 0 {
		t.Fatalf("an incomplete report: %d scenarios, %+v", len(r.Scenarios), r.Machine)
	}
}
