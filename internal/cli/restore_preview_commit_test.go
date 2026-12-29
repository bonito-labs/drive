package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

var asOfLine = regexp.MustCompile(`(?m)^As of commit (\d+)\.$`)

// versions makes docs/a.md hold v1, v2 and v3 after commits 1, 2 and 3, a
// minute apart and ending an hour ago.
func versions(t *testing.T) (*rig, []time.Time) {
	r := newRig(t)
	start := time.Now().Add(-time.Hour).Truncate(time.Second).UTC()
	var times []time.Time
	for i := range 3 {
		now := start.Add(time.Duration(i) * time.Minute)
		r.mem.SetClock(func() time.Time { return now })
		r.write("docs/a.md", "v"+strconv.Itoa(i+1))
		times = append(times, now)
	}
	r.mem.SetClock(time.Now)
	return r, times
}

func (r *rig) head() int64 {
	r.t.Helper()
	info, err := r.drive.Info(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	return info.Seq
}

func named(t *testing.T, text string) int {
	t.Helper()
	found := asOfLine.FindAllStringSubmatch(text, -1)
	if len(found) != 1 {
		t.Fatalf("want one commit line: %q", text)
	}
	n, _ := strconv.Atoi(found[0][1])
	return n
}

// Another save arrives while the question is open. What is applied has to be the
// commit that was named above the question.
func TestRestorePreviewNamesTheCommitThatIsRestored(t *testing.T) {
	person(t)
	for _, tc := range []struct {
		name string
		at   func([]time.Time) string
		path string
	}{
		{"commit number, folder", func([]time.Time) string { return "2" }, "docs"},
		{"time, folder", func(at []time.Time) string { return at[2].Add(-time.Second).Format(time.RFC3339) }, "docs"},
		{"age, one file", func([]time.Time) string { return "3510s" }, "docs/a.md"},
		{"time, whole drive", func(at []time.Time) string { return at[1].Format(time.RFC3339) }, "/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, times := versions(t)
			stdin, typed := io.Pipe()
			defer typed.Close()
			prompt := &asked{question: "Do this?", typed: typed}
			var shown string
			prompt.then = func(int) string {
				shown = prompt.String()
				if tc.path != "/" {
					r.write("other.md", "newer work")
				}
				return "y\n"
			}
			var out bytes.Buffer
			env := Env{Stdin: stdin, Stdout: &out, Stderr: prompt, Getenv: func(string) string { return "" }}
			if status := run(t.Context(), env, []string{"restore", "--at", tc.at(times), tc.path}); status != 0 {
				t.Fatalf("status %d: %s", status, prompt)
			}
			n := named(t, shown)
			if got := r.read("docs/a.md"); n != 2 || got != "v"+strconv.Itoa(n) {
				t.Fatalf("named commit %d, restored %q", n, got)
			}
			if asOfLine.Match(out.Bytes()) {
				t.Fatalf("stdout: %q", &out)
			}
		})
	}
}

func TestRestorePreviewCommitWhenNothingIsWritten(t *testing.T) {
	person(t)
	r, times := versions(t)
	unchanged := func() {
		t.Helper()
		if got := r.read("docs/a.md"); r.head() != 3 || got != "v3" {
			t.Fatalf("commit %d, %q", r.head(), got)
		}
	}

	for _, answer := range []string{"n\n", "\n", ""} {
		status, out, errOut := r.cli(answer, "restore", "--at", "1", "docs")
		if status != 0 || out != "" || named(t, errOut) != 1 || !strings.Contains(errOut, "Nothing was changed.") {
			t.Fatalf("answer %q: status %d, %q, %q", answer, status, out, errOut)
		}
		unchanged()
	}

	// --dry-run prints what it did before.
	for _, args := range [][]string{
		{"--at", times[0].Format(time.RFC3339), "docs"},
		{"--to", "copy", "--at", "2", "docs"},
	} {
		status, out, errOut := r.cli("", append([]string{"restore", "--dry-run"}, args...)...)
		if status != 0 || out == "" || errOut != "" || asOfLine.MatchString(out) {
			t.Fatalf("%v: status %d, %q, %q", args, status, out, errOut)
		}
		unchanged()
	}

	status, out, errOut := r.cli("", "restore", "--at", "0s", "docs")
	if status != 0 || out != "" || named(t, errOut) != 3 || !strings.Contains(errOut, "There is nothing to change.") {
		t.Fatalf("no-op: status %d, %q, %q", status, out, errOut)
	}
	unchanged()

	for _, args := range [][]string{
		{"--at", "2h", "docs"},
		{"--at", "9", "docs"},
		{"--at", "1", "missing"},
	} {
		status, out, errOut = r.cli("y\n", append([]string{"restore"}, args...)...)
		if status == 0 || asOfLine.MatchString(out+errOut) {
			t.Fatalf("%v: status %d, %q, %q", args, status, out, errOut)
		}
		unchanged()
	}
}

func TestRestorePreviewCommitLeavesJSONAndYesAlone(t *testing.T) {
	person(t)
	r, _ := versions(t)

	status, out, errOut := r.cli("", "restore", "--dry-run", "--json", "--at", "1", "docs")
	if status != 0 || !json.Valid([]byte(out)) || errOut != "" || asOfLine.MatchString(out) {
		t.Fatalf("json dry run: status %d, %q, %q", status, out, errOut)
	}

	status, out, errOut = r.cli("", "restore", "--yes", "--at", "1", "docs")
	if status != 0 || asOfLine.MatchString(out+errOut) || r.read("docs/a.md") != "v1" {
		t.Fatalf("--yes: status %d, %q, %q", status, out, errOut)
	}

	status, out, errOut = r.cli("y\n", "restore", "--json", "--at", "2", "docs")
	if status != 0 || !json.Valid([]byte(out)) || named(t, errOut) != 2 || r.read("docs/a.md") != "v2" {
		t.Fatalf("json: status %d, %q, %q", status, out, errOut)
	}
}
