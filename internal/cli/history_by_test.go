package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// Every choice that "Say which" offers has to differ from the others.
func TestHistoryByTellsSameNamesApart(t *testing.T) {
	const label = "Claude Code on studio"
	r := newRig(t)
	for i, user := range []string{"u_one", "u_two"} {
		r.seed = r.mem.Open(apitest.Grant{Actor: api.Actor{User: user, Name: "Sam", Label: label}})
		r.write(fmt.Sprintf("%d.txt", i), "x")
	}
	want := `bonito history: "claude" could be Sam (` + label + `) [u_one] or Sam (` + label + `) [u_two]. Say which.` + "\n"
	for _, by := range []string{label, "claude"} {
		r.expect(1, "", strings.Replace(want, `"claude"`, fmt.Sprintf("%q", by), 1), "history", "--by", by)
	}
}
