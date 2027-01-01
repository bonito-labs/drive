package merge

import "testing"

func TestJSONLoneSurrogate(t *testing.T) {
	// Decoding must not turn a lone surrogate into a literal U+FFFD.
	if _, ok := parseJSON(`{"\ud800":1,"\ufffd":2,"\\ufffd":3}`); !ok {
		t.Fatal("distinct keys treated as duplicates")
	}
}

func TestJSONEquivalentStrings(t *testing.T) {
	for _, pair := range [][2]string{
		{"\\ud800a", "\\uD800\\u0061"},
		{"\\ud800\U0001F600", "\\uD800\\ud83d\\ude00"},
		{"\u2028", `\u2028`},
		{"\uFFFD", `\ufffd`},
		{"\U0001F600", `\ud83d\ude00`},
	} {
		a, b := `"`+pair[0]+`"`, `"`+pair[1]+`"`
		left, okLeft := parseJSON(a)
		right, okRight := parseJSON(b)
		if !okLeft || !okRight || !sameNode(left, right) {
			t.Errorf("different values for %q and %q", a, b)
		}
		if _, ok := parseJSON(`{` + a + `:1,` + b + `:2}`); ok {
			t.Errorf("accepted duplicate keys %q and %q", a, b)
		}
		base := "{\n  \"first\": 1,\n  \"last\": 2\n}\n"
		ours := "{\n  " + a + ": 3,\n  \"first\": 1,\n  \"last\": 2\n}\n"
		theirs := "{\n  \"first\": 1,\n  \"last\": 2,\n  " + b + ": 4\n}\n"
		if got, ok := Merge("data.json", []byte(base), []byte(ours), []byte(theirs)); ok {
			t.Errorf("merged duplicate keys into %q", got)
		}
	}
}
