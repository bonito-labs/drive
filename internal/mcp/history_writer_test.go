package mcp

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// A name can be taken over after a rename, and past commits keep the old one.
func TestHistoryTellsApartUsersOfOneName(t *testing.T) {
	m := apitest.NewMem("test")
	for i, user := range []string{"usr_one", "usr_two", ""} {
		by := api.Actor{User: user, Name: "Alex", Label: "Claude Code", Kind: api.AgentToken, Session: "s-1"}
		put(t, m.Open(apitest.Grant{Actor: by}), "rows.csv", strings.Repeat("row\n", i+1))
	}
	got := connect(t, m.Open(ada)).ok("history", in{"path": "rows.csv"},
		"user usr_one  Claude Code (agent of Alex)  session s-1\n",
		"user usr_two  Claude Code (agent of Alex)  session s-1\n",
		"Claude Code (agent of Alex)  session s-1\n")
	want(t, strings.Count(got, "  user "), 2)
}
