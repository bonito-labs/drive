package cli

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

type countedHistory struct {
	api.Drive
	limit int
	calls *int
}

func (d countedHistory) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	*d.calls++
	opt.Limit = d.limit
	return d.Drive.History(ctx, opt)
}

func TestHistorySaysThereIsMore(t *testing.T) {
	const hint = "There are more commits. Use -n to see more, such as -n 100.\n"
	r := newRig(t)
	for i := range 20 {
		r.write(fmt.Sprintf("d/%02d.md", i), "x\n")
	}
	check := func(want bool, args ...string) {
		t.Helper()
		status, out, errOut := r.cli("", args...)
		if status != 0 || out == "" || strings.Contains(out, "There are more") || (errOut == hint) != want || !want && errOut != "" {
			t.Fatalf("%q: %d %q %q", args, status, out, errOut)
		}
	}
	check(false, "history")

	r.write("e.md", "x\n")
	check(true, "history")
	check(true, "history", "-l")
	check(true, "history", "/")
	check(false, "history", "d")
	check(false, "history", "-n", "20")
	check(false, "history", "-n", "1")
	check(false, "history", "--json")
	check(false, "history", "--by", "Ann", "--since", "1h", "-n", "30")
	check(true, "history", "--by", "Ann", "--since", "1h")
	check(false, "history", "e.md")

	r.write("d/last.md", "x\n")
	check(true, "history", "d")
}

func TestHistoryHintAsksForNoMorePages(t *testing.T) {
	r := newRig(t)
	for i := range 25 {
		r.write(fmt.Sprintf("%02d.md", i), "x\n")
	}
	mine := r.drive
	for _, tt := range []struct {
		limit, calls int
		args         []string
	}{
		{1, 21, []string{"history"}},
		{1, 21, []string{"history", "-n", "20"}},
		{20, 2, []string{"history"}},
		{21, 1, []string{"history"}},
		{0, 1, []string{"history"}},
	} {
		calls := 0
		r.drive = countedHistory{mine, tt.limit, &calls}
		if status, _, errOut := r.cli("", tt.args...); status != 0 || calls != tt.calls {
			t.Errorf("limit %d %q: status %d, %d calls, want %d, %q", tt.limit, tt.args, status, calls, tt.calls, errOut)
		}
	}
}
