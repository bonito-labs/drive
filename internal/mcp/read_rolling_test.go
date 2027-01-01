package mcp

import "testing"

func TestReadTextualPrefix(t *testing.T) {
	for _, prefix := range []string{"a\xf0\x9f\x90", "\xe2\x82", "ok\xc3"} {
		if !textual([]byte(prefix), false) || textual([]byte(prefix), true) {
			t.Errorf("incomplete rune in %q should be accepted only in a prefix", prefix)
		}
	}
	for _, prefix := range []string{"a\xff", "a\x80", "a\xe0\x80", "a\xc3x", "a\xff\xc3"} {
		if textual([]byte(prefix), false) {
			t.Errorf("accepted malformed UTF-8 in %q", prefix)
		}
	}
}
