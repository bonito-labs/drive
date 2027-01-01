package cli

import (
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"
)

// exactTimes finds the choices in a message: each is a word of its own.
var exactTimes = regexp.MustCompile(`\b\d{4}-\d\d-\d\dT[0-9:.]+(?:Z|[-+]\d\d:\d\d)\b`)

func inZone(t *testing.T, name string) bool {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return withLocalTime(t, loc)
}

// Changing time.Local in the suite races with time.Now in background work
// such as a previous test's HTTP transport closing an idle connection.
// Run just this case in a fresh process. Only that process changes the clock.
func withLocalTime(t *testing.T, loc *time.Location) bool {
	t.Helper()
	if os.Getenv("BONITO_TEST_LOCAL_CLOCK") == t.Name() {
		time.Local = loc
		return true
	}
	// Go matches each segment separately, including slashes in zone names.
	parts := strings.Split(t.Name(), "/")
	for i, part := range parts {
		parts[i] = "^" + regexp.QuoteMeta(part) + "$"
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.v", "-test.run="+strings.Join(parts, "/"))
	if testing.Short() {
		cmd.Args = append(cmd.Args, "-test.short")
	}
	cmd.Env = append(os.Environ(), "BONITO_TEST_LOCAL_CLOCK="+t.Name())
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()+" (") {
		t.Fatalf("isolated local time test: %v\n%s", err, out)
	}
	return false
}

func saveAt(t *testing.T, r *rig, path, text, at string) {
	t.Helper()
	now, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		t.Fatal(err)
	}
	r.mem.SetClock(func() time.Time { return now })
	r.write(path, text)
}

func TestParseMomentWhenClocksChange(t *testing.T) {
	const twice, skipped = "twice", "skips"
	for _, tc := range []struct {
		zone, text, problem string
		want                []string
	}{
		{"America/Los_Angeles", "2026-11-01 00:59", "", []string{"2026-11-01T00:59:59.999999999-07:00"}},
		{"America/Los_Angeles", "2026-11-01 01:00", twice, []string{"2026-11-01T01:00:59.999999999-07:00", "2026-11-01T01:00:59.999999999-08:00"}},
		{"America/Los_Angeles", "2026-11-01T01:59", twice, []string{"2026-11-01T01:59:59.999999999-07:00", "2026-11-01T01:59:59.999999999-08:00"}},
		{"America/Los_Angeles", "2026-11-01 01:30:20", twice, []string{"2026-11-01T01:30:20-07:00", "2026-11-01T01:30:20-08:00"}},
		{"America/Los_Angeles", "2026-11-01 01:30:20.5", twice, []string{"2026-11-01T01:30:20.5-07:00", "2026-11-01T01:30:20.5-08:00"}},
		{"America/Los_Angeles", "2026-11-01 02:00", "", []string{"2026-11-01T02:00:59.999999999-08:00"}},
		{"America/Los_Angeles", "2026-11-01T01:30:20-08:00", "", []string{"2026-11-01T01:30:20-08:00"}},
		{"America/Los_Angeles", "2026-11-01T08:30:20Z", "", []string{"2026-11-01T01:30:20-07:00"}},
		{"America/Los_Angeles", "2026-03-08 01:59", "", []string{"2026-03-08T01:59:59.999999999-08:00"}},
		{"America/Los_Angeles", "2026-03-08 02:00", skipped, nil},
		{"America/Los_Angeles", "2026-03-08 02:59:59", skipped, nil},
		{"America/Los_Angeles", "2026-03-08 03:00:00", "", []string{"2026-03-08T03:00:00-07:00"}},
		{"Europe/London", "2026-10-25 01:30", twice, []string{"2026-10-25T01:30:59.999999999+01:00", "2026-10-25T01:30:59.999999999Z"}},
		{"Europe/Berlin", "2026-10-25 02:30", twice, []string{"2026-10-25T02:30:59.999999999+02:00", "2026-10-25T02:30:59.999999999+01:00"}},

		// Half an hour, and a whole day.
		{"Australia/Lord_Howe", "2019-04-07 01:29", "", []string{"2019-04-07T01:29:59.999999999+11:00"}},
		{"Australia/Lord_Howe", "2019-04-07 01:45", twice, []string{"2019-04-07T01:45:59.999999999+11:00", "2019-04-07T01:45:59.999999999+10:30"}},
		{"Australia/Lord_Howe", "2019-10-06 02:15", skipped, nil},
		{"Australia/Lord_Howe", "2019-10-06 02:30", "", []string{"2019-10-06T02:30:59.999999999+11:00"}},
		{"Pacific/Apia", "2011-12-30 12:00", skipped, nil},

		// Days that are longer or shorter, or change at midnight.
		{"America/Los_Angeles", "2026-11-01", "", []string{"2026-11-01T23:59:59.999999999-08:00"}},
		{"America/Los_Angeles", "2026-03-08", "", []string{"2026-03-08T23:59:59.999999999-07:00"}},
		{"America/Santiago", "2019-09-07", "", []string{"2019-09-07T23:59:59.999999999-04:00"}},
		{"America/Santiago", "2019-09-08", "", []string{"2019-09-08T23:59:59.999999999-03:00"}},
		{"America/Santiago", "2019-04-06", "", []string{"2019-04-06T23:59:59.999999999-04:00"}},
		{"America/Santiago", "2019-04-06 23:30", twice, []string{"2019-04-06T23:30:59.999999999-03:00", "2019-04-06T23:30:59.999999999-04:00"}},
		{"America/Toronto", "1919-03-30", "", []string{"1919-03-30T23:29:59.999999999-05:00"}},
		{"Pacific/Apia", "2011-12-30", skipped, nil},
		{"UTC", "2028-12-31 12:00", "", []string{"2028-12-31T12:00:59.999999999Z"}},
	} {
		t.Run(tc.zone+" "+tc.text, func(t *testing.T) {
			if !inZone(t, tc.zone) {
				return
			}
			got, err := parseMoment(tc.text)
			if tc.problem == "" {
				if err != nil || got.Local().Format(time.RFC3339Nano) != tc.want[0] {
					t.Fatalf("got %v %v, want %s", got.Local().Format(time.RFC3339Nano), err, tc.want[0])
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.problem) || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("got %v %v, want it refused because the clock here %s", got, err, tc.problem)
			}
			if choices := exactTimes.FindAllString(err.Error(), -1); !slices.Equal(choices, tc.want) {
				t.Errorf("choices %q, want %q", choices, tc.want)
			}
		})
	}
}

// When clocks go back, history distinguishes two saves in the same printed minute.
// Restore changes nothing until it is told which, and each choice it prints works.
func TestRestoreAtAMinuteThatComesTwice(t *testing.T) {
	if !inZone(t, "America/Los_Angeles") {
		return
	}
	r := newRig(t)
	saveAt(t, r, "d/a.md", "first\n", "2026-11-01T01:30:59.75-07:00")
	saveAt(t, r, "d/a.md", "between\n", "2026-11-01T01:50:00-07:00")
	saveAt(t, r, "d/a.md", "second\n", "2026-11-01T01:30:59.75-08:00")
	saveAt(t, r, "d/a.md", "later\n", "2026-11-02T12:00:00-08:00")
	before := r.head()
	status, listed, errOut := r.cli("", "history", "d/a.md")
	if status != 0 || !strings.Contains(listed, "2026-11-01T01:30:59.75-07:00") || !strings.Contains(listed, "2026-11-01T01:30:59.75-08:00") {
		t.Fatalf("history: %d %q %q", status, listed, errOut)
	}

	status, out, errOut := r.cli("", "restore", "--at", "2026-11-01 01:30", "d", "--yes")
	if status != ExitUsage || out != "" || r.head() != before || r.read("d/a.md") != "later\n" {
		t.Fatalf("exit %d, %q, %q, commit %d, want it refused at commit %d", status, out, errOut, r.head(), before)
	}
	choices := exactTimes.FindAllString(errOut, -1)
	if len(choices) != 2 {
		t.Fatalf("want two choices: %q", errOut)
	}
	for i, want := range []string{"first\n", "second\n"} {
		if status, _, errOut := r.cli("", "restore", "--at", choices[i], "d", "--yes"); status != 0 || r.read("d/a.md") != want {
			t.Errorf("--at %s: exit %d %q, got %q, want %q", choices[i], status, errOut, r.read("d/a.md"), want)
		}
	}
}

func TestRestoreAtASkippedMinute(t *testing.T) {
	if !inZone(t, "America/Los_Angeles") {
		return
	}
	r := newRig(t)
	saveAt(t, r, "d/a.md", "1\n", "2026-03-08T01:10:00-08:00")
	saveAt(t, r, "d/a.md", "2\n", "2026-03-08T03:10:00-07:00")
	r.expect(ExitUsage, "", "bonito restore: the clock here skips \"2026-03-08 02:30\". Use a time before or after that.\n",
		"restore", "--at", "2026-03-08 02:30", "d", "--yes")
	if got := r.read("d/a.md"); got != "2\n" {
		t.Errorf("got %q", got)
	}
}

// The earliest time that works is one that restore accepts.
func TestRestoreSuggestsATimeThatWorks(t *testing.T) {
	if !inZone(t, "America/Los_Angeles") {
		return
	}
	r := newRig(t)
	saveAt(t, r, "d/a.md", "1\n", "2026-11-01T01:30:20.25-08:00")
	saveAt(t, r, "d/a.md", "2\n", "2026-11-02T12:00:00-08:00")
	const works = "2026-11-01T01:30:20.25-08:00"
	r.expect(3, "", "The earliest time that works is "+works+".", "restore", "--at", "2026-11-01T01:30:20-07:00", "d", "--dry-run")
	r.expect(0, "reverted  d/a.md  It gets its earlier content back.\n", "", "restore", "--at", works, "d", "--dry-run")
}
