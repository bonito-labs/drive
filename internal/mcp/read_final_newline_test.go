package mcp

import (
	"strings"
	"testing"
)

func TestReadShowsMissingFinalNewline(t *testing.T) {
	const mark = "No newline at end of file."
	for _, tc := range []struct {
		name, text string
		missing    bool
	}{
		{"empty", "", false},
		{"LF", "ready\n", false},
		{"CRLF", "ready\r\n", false},
		{"no LF", "ready", true},
		{"final CR", "ready\r", true},
		{"after CRLF", "ready\r\ndone", true},
		{"long terminated", strings.Repeat("x", 256<<10) + "\n", false},
		{"long open", strings.Repeat("x", 256<<10), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, a := pair(t)
			put(t, d, "log.txt", tc.text)
			head, _, _ := strings.Cut(a.ok("read", in{"path": "log.txt"}), "\n")
			want(t, strings.Contains(head, mark), tc.missing)
		})
	}

	d, a := pair(t)
	old := put(t, d, "log.txt", "one\ntwo")
	partial := a.ok("read", in{"path": "log.txt", "lines": 1}, "Continue with start_line 2.")
	want(t, strings.Contains(partial, mark), false)
	a.ok("read", in{"path": "log.txt", "start_line": 2}, mark, "2\ttwo")
	a.refused("write", in{"path": "log.txt", "append": true, "content": "three"}, "ends with a newline")
	want(t, content(t, d, "log.txt"), "one\ntwo")
	put(t, d, "log.txt", "one\ntwo\n")
	a.ok("read", in{"path": "log.txt", "rev": old.Rev}, mark)
	a.ok("read", in{"file_id": old.ID, "rev": old.Rev, "start_line": 2}, mark)
	want(t, strings.Contains(a.ok("read", in{"path": "log.txt"}), mark), false)
	a.ok("write", in{"path": "log.txt", "append": true, "content": "three"}, "Appended")
	want(t, content(t, d, "log.txt"), "one\ntwo\nthree\n")
}
