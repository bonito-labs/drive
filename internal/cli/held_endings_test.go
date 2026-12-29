package cli

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

func TestApproveShowsChangedLineEndings(t *testing.T) {
	a := newComputer(t)
	a.up(t)
	a.ok(t, "rules", "add", "ask-first", "CLAUDE.md")
	secret := strings.TrimSpace(a.ok(t, "token", "create", "--label", "robot").out)
	open := func(token string) api.Drive {
		d, err := client.New(client.Config{URL: a.saved(t).URL, Token: token}).Open(t.Context(), "Drive")
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	put := func(key string, d api.Drive, base int64, text string) (api.CommitResult, error) {
		return d.Commit(t.Context(), api.CommitRequest{Key: key, Ops: []api.Op{{Kind: api.OpPut, Path: "CLAUDE.md", Base: base,
			Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}}})
	}
	person := open(a.saved(t).Token)
	if _, err := put("first", person, 0, "one\ntwo\n"); err != nil {
		t.Fatal(err)
	}
	now, err := person.Stat(t.Context(), "CLAUDE.md")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := put("crlf", open(secret), now.Rev, "one\r\ntwo\r\n"); api.CodeOf(err) != api.CodeHeld {
		t.Fatal(err)
	}
	holds, err := person.Holds(t.Context())
	if err != nil || len(holds) != 1 {
		t.Fatal(holds, err)
	}
	r := a.ok(t, "approve", holds[0].ID, "--yes")
	if want := "-one\n-two\n+one<U+000D>\n+two<U+000D>\n"; !strings.Contains(r.errOut, want) {
		t.Errorf("no %q in %s", want, r.errOut)
	}
}
