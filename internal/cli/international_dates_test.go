package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

// The UTC boundary is the first whole second after the change. Check the
// local readings independently of the CLI, including the date on each side.
func TestInternationalSnapshots(t *testing.T) {
	for _, tc := range []struct{ zone, boundary, before, after, text string }{
		{"America/New_York", "2024-11-03T06:00:00Z", "2024-11-03T01:59:59-04:00", "2024-11-03T01:00:00-05:00", "2024-11-03 — L’horloge recule d’une heure 🍂"},
		{"Europe/Berlin", "2024-03-31T01:00:00Z", "2024-03-31T01:59:59+01:00", "2024-03-31T03:00:00+02:00", "Die Kirchturmuhr überspringt eine Stunde, während die Straßen Berlins noch im Dunkeln liegen."},
		{"Asia/Kathmandu", "2024-02-28T18:15:00Z", "2024-02-28T23:59:59+05:45", "2024-02-29T00:00:00+05:45", "काठमाडौंमा मध्यरातको घण्टी बज्यो र फेब्रुअरी २९ सुरु भयो।"},
		{"Pacific/Apia", "2011-12-30T10:00:00Z", "2011-12-29T23:59:59-10:00", "2011-12-31T00:00:00+14:00", "Na matou momoe i le Aso Tofi ma feala i le Aso Toʻonaʻi."},
		{"Australia/Lord_Howe", "2024-04-06T15:00:00Z", "2024-04-07T01:59:59+11:00", "2024-04-07T01:30:00+10:30", "Synthetic sensor readings across the thirty-minute autumn clock rollback."},
		{"Pacific/Kiritimati", "2024-12-31T10:00:00Z", "2024-12-31T23:59:59+14:00", "2025-01-01T00:00:00+14:00", "Kiribati"},
		{"America/St_Johns", "2025-01-01T03:30:00Z", "2024-12-31T23:59:59-03:30", "2025-01-01T00:00:00-03:30", "Nouvel an"},
		{"Asia/Tokyo", "2019-04-30T15:00:00Z", "2019-04-30T23:59:59+09:00", "2019-05-01T00:00:00+09:00", "令和"},
		{"Asia/Kolkata", "2000-02-29T18:30:00Z", "2000-02-29T23:59:59+05:30", "2000-03-01T00:00:00+05:30", "मार्च"},
		{"Pacific/Chatham", "2024-09-28T14:00:00Z", "2024-09-29T02:44:59+12:45", "2024-09-29T03:45:00+13:45", "Rēkohu"},
		{"America/Santiago", "2019-09-08T04:00:00Z", "2019-09-07T23:59:59-04:00", "2019-09-08T01:00:00-03:00", "Día"},
		{"Europe/London", "2024-10-27T01:00:00Z", "2024-10-27T01:59:59+01:00", "2024-10-27T01:00:00Z", "Autumn £"},
	} {
		t.Run(tc.zone, func(t *testing.T) {
			if !inZone(t, tc.zone) {
				return
			}
			boundary, err := time.Parse(time.RFC3339, tc.boundary)
			if err != nil {
				t.Fatal(err)
			}
			r := newRig(t)
			const file = "d/a.md"
			var readings [2]time.Time
			var contents [2]string
			for i, local := range []string{tc.before, tc.after} {
				at := boundary.Add(time.Duration(i-1)*time.Second + 123456789*time.Nanosecond)
				if got := at.Local().Format(time.RFC3339); got != local {
					t.Fatalf("zone fixture: %s, want %s", got, local)
				}
				readings[i] = at
				contents[i] = tc.text + "\r\n" + local + "\x00\xff\n"
				saveAt(t, r, file, contents[i], at.Format(time.RFC3339Nano))
			}
			saveAt(t, r, file, "later", boundary.Add(48*time.Hour).Format(time.RFC3339))
			// Use the actual timestamps a person would copy from history.
			// In a fold the local clock goes backwards, so an exact offset
			// is needed to disambiguate both readings.
			code, listed, msg := r.cli("", "history", file)
			stamps := clock.FindAllString(listed, -1)
			if code != 0 || len(stamps) != 3 {
				t.Fatalf("history: %d %q %q", code, listed, msg)
			}
			for i, at := range readings {
				seq := int64(i + 1)
				local := at.Local().Format("2006-01-02T15:04:05.999999999-07:00")
				printed := stamps[2-i]
				wantStamp := at.Local().Format("2006-01-02 15:04")
				if tc.after < tc.before {
					wantStamp = at.Local().Format(time.RFC3339Nano)
				}
				if printed != wantStamp {
					t.Fatalf("history for commit %d: got %q, want %q", seq, printed, wantStamp)
				}

				code, out, msg := r.cli("", "history", "--json", "--since", local, file)
				lines := strings.Split(strings.TrimSpace(out), "\n")
				if code != 0 || len(lines) != 3-i {
					t.Fatalf("history %s: %d %s %s", local, code, out, msg)
				}
				var change api.Change
				if err := json.Unmarshal([]byte(lines[len(lines)-1]), &change); err != nil || !change.Time.Equal(at) || change.Seq != seq {
					t.Fatalf("history %s: %v %s", local, err, out)
				}
				if prev, err := history.At(t.Context(), r.drive, at.Add(-time.Nanosecond)); err != nil || prev != seq-1 {
					t.Fatalf("one nanosecond before %s: commit %d, want %d, %v", local, prev, seq-1, err)
				}
				for j, word := range []string{local, at.Format(time.RFC3339Nano), printed} {
					checkSnapshotAt(t, r, word, seq, at, contents[i], fmt.Sprintf("copy-%d-%d", i, j))
				}
			}
			if got := r.read(file); got != "later" {
				t.Fatalf("restore --to changed the source to %q", got)
			}
		})
	}
}

func checkSnapshotAt(t *testing.T, r *rig, word string, seq int64, at time.Time, want, dest string) {
	t.Helper()
	to := filepath.Join(t.TempDir(), "out")
	code, out, msg := r.cli("", "export", "--json", "--at", word, to, "x/d")
	var receipt exportSummary
	if err := json.Unmarshal([]byte(out), &receipt); err != nil || code != 0 || receipt.Seq != seq || receipt.Files != 1 || receipt.Bytes != int64(len(want)) {
		t.Fatalf("export %s: want commit %d and %d bytes, got %d %s %s (%v)", word, seq, len(want), code, out, msg, err)
	}
	path := filepath.Join(to, "a.md")
	if b, err := os.ReadFile(path); err != nil || string(b) != want {
		t.Fatalf("export %s: got %q, want %q (%v)", word, b, want, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Windows stores file timestamps in 100 ns units.
	if mt := info.ModTime(); !mt.Equal(at) && !mt.Equal(at.Truncate(100*time.Nanosecond)) {
		t.Fatalf("export %s: modification time %v, want %v", word, mt, at)
	}

	if code, _, msg := r.cli("", "restore", "--at", word, "--to", dest, "d"); code != 0 {
		t.Fatalf("restore %s: %d %s", word, code, msg)
	}
	if got := r.read(dest + "/a.md"); got != want {
		t.Fatalf("restore %s: got %q, want %q", word, got, want)
	}
	entry, err := r.drive.Stat(t.Context(), dest+"/a.md")
	if err != nil || !entry.ModTime.Equal(at) {
		t.Fatalf("restore %s: modification time %v, want %v (%v)", word, entry.ModTime, at, err)
	}
}

func TestHistorySinceClockCorrection(t *testing.T) {
	if !inZone(t, "America/New_York") {
		return
	}
	r := newRig(t)
	saveAt(t, r, "a.md", "included", "2024-11-03T01:00:01-05:00")
	saveAt(t, r, "a.md", "excluded", "2024-11-03T01:59:59-04:00")
	saveAt(t, r, "a.md", "included again", "2024-11-03T06:00:02Z")
	drive := r.drive
	for _, limit := range []int{0, 1} {
		r.drive = countedHistory{drive, limit, new(int)}
		r.says(0, "", "3  TIME  Ann (laptop)\n    edited    a.md\n1  TIME  Ann (laptop)\n    new       a.md\n",
			"history", "--since", "2024-11-03T06:00:00Z", "a.md")
	}
}

// The only qualifying edit by Ann is on the page after a clock correction.
func TestHistoryBySinceClockCorrection(t *testing.T) {
	if !inZone(t, "America/New_York") {
		return
	}
	r := newRig(t)
	saveAt(t, r, "a.md", "earlier commit", "2024-11-03T06:00:01Z")
	saveAt(t, r, "a.md", "clock corrected", "2024-11-03T05:59:59Z")
	r.drive = countedHistory{r.drive, 1, new(int)}
	r.says(0, "", "1  TIME  Ann (laptop)\n    new       a.md\n",
		"history", "--by", "Ann", "--since", "2024-11-03T06:00:00Z", "a.md")
}
