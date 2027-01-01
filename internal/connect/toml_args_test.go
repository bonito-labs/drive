package connect

import "testing"

func TestTOMLArgumentTypes(t *testing.T) {
	want := []field{{"args", []string{"42"}}}
	for _, tc := range []struct {
		arg   string
		match bool
	}{
		{"42", false},
		{`"42"`, true},
	} {
		doc, err := parseTOMLDoc([]byte("[mcp_servers.bonito]\nargs = [" + tc.arg + "]\n"))
		if err != nil {
			t.Fatal(err)
		}
		have, _ := doc.entry("bonito")
		if got := same(have, want, []string{"args"}); got != tc.match {
			t.Errorf("args = [%s] matches string argument: got %t, want %t", tc.arg, got, tc.match)
		}
	}
}
