package cli

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// failList answers a listing with an error when fail says so.
type failList struct {
	api.Drive
	fail func(api.ListOptions) bool
}

func (d failList) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	if d.fail(opt) {
		return api.EntryPage{}, errors.New("connection lost")
	}
	return d.Drive.List(ctx, opt)
}

func TestLsLaterPageFails(t *testing.T) {
	r := newRig(t)
	for _, name := range []string{"d/a", "d/b", "d/c"} {
		r.write(name, name)
	}
	r.drive = failList{pages{r.drive}, func(opt api.ListOptions) bool { return opt.Cursor != "" }}
	r.expect(1, "a\nb\n", "connection lost", "ls", "d")
	r.expect(1, "a\nb\n", "connection lost", "ls", "--as-of", "3", "d")

	status, out, errOut := r.cli("", "ls", "--json", "d")
	var names []string
	for line := range strings.Lines(out) {
		var e api.Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Errorf("%q: %v", line, err)
		}
		names = append(names, e.Name)
	}
	if status != 1 || !slices.Equal(names, []string{"a", "b"}) || !strings.Contains(errOut, "connection lost") {
		t.Errorf("status %d, %q, stderr %q", status, names, errOut)
	}
}

func TestLsAsOfFileLookupFails(t *testing.T) {
	r := newRig(t)
	r.write("d/a", "a")
	r.drive = failList{r.drive, func(opt api.ListOptions) bool { return opt.Folder == "d" }}
	r.expect(1, "", "connection lost", "ls", "--as-of", "1", "d/a")
	r.expect(3, "", "no/a: There is nothing there.", "ls", "--as-of", "1", "no/a")
}

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestLsSaysWhenItCannotWrite(t *testing.T) {
	r := newRig(t)
	r.write("d/a", "a")
	for _, args := range [][]string{{"ls", "d"}, {"ls", "d/a"}, {"ls", "--as-of", "1", "d/a"}} {
		var errOut strings.Builder
		env := Env{Stdin: strings.NewReader(""), Stdout: fullDisk{}, Stderr: &errOut, Getenv: func(string) string { return "" }}
		if status := run(t.Context(), env, args); status != 1 || !strings.Contains(errOut.String(), "disk full") {
			t.Errorf("%q: status %d, stderr %q", args, status, errOut.String())
		}
	}
}
