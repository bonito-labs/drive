package mcp

import (
	"fmt"
	"strings"
	"testing"
)

func TestReadUTF8LineBoundaries(t *testing.T) {
	t.Run("complete", func(t *testing.T) {
		d, a := pair(t)
		// The CR counts toward maxLine. The last line has no delimiter.
		first := strings.Repeat("é", maxLine/2-1) + "a"
		last := strings.Repeat("é", maxLine/2)
		put(t, d, "fits.txt", first+"\r\n"+last)
		a.ok("read", in{"path": "fits.txt"}, "CRLF", "1\t"+first+"\n2\t"+last)
		a.ok("write", in{"path": "fits.txt", "content": "short"}, "Saved fits.txt")
		want(t, content(t, d, "fits.txt"), "short")
	})
	t.Run("split rune and continue", func(t *testing.T) {
		d, a := pair(t)
		// The initial ASCII byte puts a rune across the 256 KiB buffer boundary.
		first := "x" + strings.Repeat("é", 128<<10) + "\r\n"
		text := first + "end\r\n"
		put(t, d, "wide.txt", text)
		marker := fmt.Sprintf("the line has %d bytes", len(first))
		got := a.ok("read", in{"path": "wide.txt", "lines": 1}, marker, "Continue with start_line 2.")
		want(t, strings.Contains(got, "�"), false)
		a.ok("read", in{"path": "wide.txt", "start_line": 2}, "CRLF", "2\tend")
		a.refused("write", in{"path": "wide.txt", "content": "short"}, "only a part of it")
		want(t, content(t, d, "wide.txt") == text, true)
	})
}
