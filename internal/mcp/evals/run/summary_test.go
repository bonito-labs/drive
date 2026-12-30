package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func checkSummary(t *testing.T, records, want string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "results.jsonl")
	if err := os.WriteFile(path, []byte(strings.TrimSpace(records)), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := summarize(path, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	for i, line := range lines {
		lines[i] = strings.Join(strings.Fields(line), " ")
	}
	if got := strings.Join(lines, "\n"); got != strings.TrimSpace(want) {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestSummaryRequestedModels(t *testing.T) {
	checkSummary(t, `
{"agent":"claude","way":"mcp","task":"a","model":"beta","served":["same"],"ok":true,"seconds":12,"cost_usd":2}
{"agent":"claude","way":"mcp","task":"a","model":"alpha","served":["same"],"seconds":6,"cost_usd":1}
{"agent":"claude","way":"mcp","task":"a","ok":true,"seconds":20}
{"agent":"claude","way":"files","task":"b","model":"alpha","seconds":8}
{"agent":"claude","way":"mcp","task":"a","model":"alpha","served":["other"],"ok":true,"seconds":4}
{"agent":"claude","way":"mcp","task":"a","model":"gamma","blocked":true}
`, `
agent way task ok turns calls in cached out sec wrong usd model
claude mcp a 1/1 - - - - - 20 0 0.00 -
claude mcp TOTAL 1/1 - - - - - 20 0 0.00 -
all TOTAL 1/1 - - - - - 20 0 0.00 -
claude files b 0/1 - - - - - 8 0 0.00 alpha
claude mcp a 1/2 - - - - - 5 0 1.00 alpha
claude files TOTAL 0/1 - - - - - 8 0 0.00 alpha
claude mcp TOTAL 1/2 - - - - - 5 0 1.00 alpha
all TOTAL 1/3 - - - - - 6 0 1.00 alpha
claude mcp a 1/1 - - - - - 12 0 2.00 beta
claude mcp TOTAL 1/1 - - - - - 12 0 2.00 beta
all TOTAL 1/1 - - - - - 12 0 2.00 beta
1 run stopped by a sign-in or a limit is left out
`)
}

func TestSummaryMeasuredZeros(t *testing.T) {
	checkSummary(t, `
{"agent":"codex","way":"mcp","task":"a","model":"one","calls":[],"input_tokens":0,"cached_tokens":20,"output_tokens":0,"seconds":0}
{"agent":"codex","way":"mcp","task":"a","model":"one","calls":[{"error":true},{}],"input_tokens":10,"cached_tokens":0,"output_tokens":8,"seconds":10}
{"agent":"codex","way":"mcp","task":"a","model":"one","calls":null,"input_tokens":0,"cached_tokens":0,"output_tokens":0}
{"agent":"codex","way":"mcp","task":"a","model":"one","input_tokens":5,"cached_tokens":null,"seconds":null}
{"agent":"codex","way":"mcp","task":"a","model":"other","blocked":true}
`, `
agent way task ok turns calls in cached out sec wrong usd
codex mcp a 0/4 - 1 5 10 4 5 1 0.00
codex mcp TOTAL 0/4 - 1 5 10 4 5 1 0.00
all TOTAL 0/4 - 1 5 10 4 5 1 0.00
1 run stopped by a sign-in or a limit is left out
`)
}

func TestSummaryHistoricalResults(t *testing.T) {
	checkSummary(t, `
{"agent":"claude","way":"mcp","task":"a","ok":true,"turns":2,"calls":null,"input_tokens":0,"cached_tokens":0,"output_tokens":0,"seconds":10}
{"agent":"claude","way":"mcp","task":"a","turns":4,"calls":[{"error":true}],"seconds":30}
`, `
agent way task ok turns calls in cached out sec wrong usd
claude mcp a 1/2 3 1 - - - 20 1 0.00
claude mcp TOTAL 1/2 3 1 - - - 20 1 0.00
all TOTAL 1/2 3 1 - - - 20 1 0.00
`)
}

func TestSummaryPartialMeasurements(t *testing.T) {
	checkSummary(t, `
{"agent":"codex","way":"files","task":"a","calls":[],"cached_tokens":0,"seconds":0}
`, `
agent way task ok turns calls in cached out sec wrong usd
codex files a 0/1 - 0 - 0 - 0 0 0.00
codex files TOTAL 0/1 - 0 - 0 - 0 0 0.00
all TOTAL 0/1 - 0 - 0 - 0 0 0.00
`)
}

func TestSummaryOnlyBlocked(t *testing.T) {
	checkSummary(t, `
{"model":"alpha","blocked":true}
{"model":"beta","blocked":true}
`, `
agent way task ok turns calls in cached out sec wrong usd
all TOTAL 0/0 - - - - - - 0 0.00
2 runs stopped by a sign-in or a limit are left out
`)
}

func TestSummary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.jsonl")
	var lines []string
	for _, r := range []result{
		{Agent: "claude", Way: "mcp", Task: "a", OK: true, Turns: 2, Seconds: 10},
		{Agent: "claude", Way: "mcp", Task: "a", Turns: 4, Seconds: 30, Calls: []toolUse{{Name: "edit", Error: true}}},
		{Agent: "codex", Way: "mcp", Task: "a", Blocked: true},
	} {
		line, _ := json.Marshal(r)
		lines = append(lines, string(line))
	}
	os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
	var out strings.Builder
	if err := summarize(path, &out); err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(strings.Split(out.String(), "\n")[1])
	if !slices.Equal(fields, []string{"claude", "mcp", "a", "1/2", "3", "1", "-", "-", "-", "20", "1", "0.00"}) || !strings.Contains(out.String(), "1 run stopped") {
		t.Error(out.String())
	}
}
