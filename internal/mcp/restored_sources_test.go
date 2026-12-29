package mcp

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestStaleRestoredSource(t *testing.T) {
	d, a := pair(t)
	first := put(t, d, "reports/out", "A")
	base := put(t, d, first.Path, "B").Rev
	_, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{
		Kind: api.OpPut, ID: first.ID, Base: base, ModTime: &first.ModTime, Content: &api.Content{Size: 1, Inline: []byte("A")},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	put(t, d, first.Path, "C")
	a.ok("restore", in{"path": first.Path, "rev": first.Rev})
	got := a.ok("history", in{"path": "reports", "stale": true}, "reports/out was restored", "inputs are unknown")
	if strings.Contains(got, "No recorded inputs") || strings.Contains(got, "No file here") {
		t.Fatal(got)
	}
}

// A limited reader sees the file arrive as a restore. Keep the confirmed
// change for the other restored file without naming a private candidate.
func TestStaleRestoredSourcesWithLimitedHistory(t *testing.T) {
	m := apitest.NewMem("test")
	d := m.Open(ada)
	a := connect(t, m.Open(bot))
	put(t, d, "reports/data", "one")
	a.ok("read", in{"path": "reports/data"})
	a.ok("write", in{"path": "reports/known", "content": "one"})
	known, err := d.Stat(t.Context(), "reports/known")
	if err != nil {
		t.Fatal(err)
	}
	put(t, d, known.Path, "two")
	a.ok("restore", in{"path": known.Path, "rev": known.Rev})
	put(t, d, "reports/data", "two")
	hidden := put(t, d, "private/out", "unrelated")
	_, err = d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{
		Kind: api.OpMove, ID: hidden.ID, Base: hidden.Rev, To: "reports/new",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	reader := connect(t, m.Open(apitest.Grant{Actor: bot.Actor, Prefix: "reports", ReadOnly: true}))
	got := reader.ok("history", in{"path": "reports", "stale": true}, "reports/known  rev 2", "from reports/data rev 1", "reports/new was restored", "inputs are unknown")
	if strings.Contains(got, "private") || strings.Contains(got, "No recorded inputs") {
		t.Fatal(got)
	}
}
