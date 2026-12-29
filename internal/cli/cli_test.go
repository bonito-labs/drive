package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestExitStatus(t *testing.T) {
	stale := api.Errorf(api.CodeStale, "a.md changed since you read it.")
	for _, c := range []struct {
		err    error
		status int
		stderr string
	}{
		{nil, 0, ""},
		{errors.New("no luck"), 1, "bonito try-exit: no luck\n"},
		{Usagef("say what"), 2, "bonito try-exit: say what\n"},
		{api.Errorf(api.CodeNotFound, "There is nothing there."), 3, "bonito try-exit: There is nothing there.\n"},
		{stale, 4, "bonito try-exit: a.md changed since you read it.\n"},
		{fmt.Errorf("saving: %w", stale), 4, "bonito try-exit: saving: stale: a.md changed since you read it.\n"},
		{api.Errorf(api.CodeForbidden, "This access is read only."), 5, "bonito try-exit: This access is read only.\n"},
		{Exit(1, nil), 1, ""},
		{Exit(7, errors.New("odd")), 7, "bonito try-exit: odd\n"},
	} {
		old := commands
		Register(Command{Name: "try-exit", Run: func(context.Context, Env, []string) error { return c.err }})
		var out, stderr bytes.Buffer
		got := run(t.Context(), Env{Getenv: func(string) string { return "" }, Stdout: &out, Stderr: &stderr}, []string{"try-exit"})
		commands = old
		if got != c.status || stderr.String() != c.stderr {
			t.Errorf("%v: status %d, %q", c.err, got, stderr.String())
		}
	}
}
