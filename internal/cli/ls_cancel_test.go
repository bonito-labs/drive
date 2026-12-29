package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// interruptedList is cancelled before its second page.
type interruptedList struct {
	pages
	cancel func()
}

func (d *interruptedList) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	if opt.Cursor != "" {
		d.cancel()
		return api.EntryPage{}, ctx.Err()
	}
	return d.pages.List(ctx, opt)
}

func TestLsStoppedSaysTheListIsNotWhole(t *testing.T) {
	r := newRig(t)
	for _, name := range []string{"a", "b", "c"} {
		r.write(name, name)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.drive = &interruptedList{pages{r.drive}, cancel}
	var out, errOut strings.Builder
	status := run(ctx, Env{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut, Getenv: func(string) string { return "" }}, []string{"ls"})
	if status != ExitFailed || out.String() != "a\nb\n" || errOut.String() != "bonito ls: Stopped before the whole list was shown.\n" {
		t.Errorf("status %d, stdout %q, stderr %q", status, out.String(), errOut.String())
	}
}
