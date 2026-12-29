package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

// One commit can move files into a folder and then delete that. A rule that
// holds it for another file must not hide how many go.
func TestApproveByRuleCountsWhatGoes(t *testing.T) {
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
	put := func(path string) api.Op {
		return api.Op{Kind: api.OpPut, Path: path, Content: &api.Content{Size: 1, Inline: []byte("x")}}
	}
	first := api.CommitRequest{Key: "first", Ops: []api.Op{put("tmp/one")}}
	for i := range 60 {
		first.Ops = append(first.Ops, put(fmt.Sprintf("research/%02d", i)))
	}
	person := open(a.saved(t).Token)
	if _, err := person.Commit(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	research, err := person.Stat(t.Context(), "research")
	if err != nil {
		t.Fatal(err)
	}
	_, err = open(secret).Commit(t.Context(), api.CommitRequest{Key: "all", Ops: []api.Op{put("CLAUDE.md"),
		{Kind: api.OpMove, ID: research.ID, Base: research.Rev, To: "tmp/r"}, {Kind: api.OpDelete, Path: "tmp", Base: research.Rev}}})
	if api.CodeOf(err) != api.CodeHeld {
		t.Fatal(err)
	}
	holds, err := person.Holds(t.Context())
	if err != nil || len(holds) != 1 || holds[0].Reason != api.HeldByRule {
		t.Fatal(holds, err)
	}
	id := holds[0].ID
	if out := a.ok(t, "approve").out; !strings.Contains(out, "  It also deletes 61 files.\n") {
		t.Errorf("the list says %s", out)
	}
	if out := a.ok(t, "approve", "--list", id).out; strings.Count(out, "\n") != 61 || !strings.Contains(out, "tmp/r/59\n") {
		t.Errorf("--list says %s", out)
	}
	r := a.ok(t, "approve", id, "--yes")
	for _, want := range []string{"Delete the folder tmp with 61 files\n", "In all, a yes deletes 61 files:\n", "  60 files in tmp/r\n", "approve --list " + id} {
		if !strings.Contains(r.errOut, want) {
			t.Errorf("no %q in %s", want, r.errOut)
		}
	}
	if want := "Done. The change is in the drive.\nDeleted 61 files.\n"; r.out != want {
		t.Errorf("after the yes: %q", r.out)
	}
}
