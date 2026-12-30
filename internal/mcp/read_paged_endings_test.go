package mcp

import (
	"strings"
	"testing"
)

func TestReadPagedMixedEndings(t *testing.T) {
	d, a := pair(t)
	for path, text := range map[string]string{
		"crlf-first": "one\r\ntwo\n",
		"lf-first":   "one\ntwo\r\n",
		"open-last":  "one\r\ntwo\nthree",
	} {
		put(t, d, path, text)
		a.ok("read", in{"path": path, "lines": 1}, "start_line 2")
		second := a.ok("read", in{"path": path, "start_line": 2, "lines": 1})
		if path == "open-last" {
			a.ok("read", in{"path": path, "start_line": 3, "lines": 1})
		}
		a.refused("write", in{"path": path, "content": "short"}, "only a part of it")
		want(t, content(t, d, path), text)
		want(t, strings.Contains(second, "others in LF"), true)

		// An exact byte read still counts as seeing the entire revision.
		a.ok("read", in{"path": path, "offset": 0}, text)
		a.ok("write", in{"path": path, "content": "short"}, "Saved "+path)
	}
}

func TestReadPagedEndingsAcrossGapAndRevision(t *testing.T) {
	d, a := pair(t)
	old := put(t, d, "a", "one\ntwo\nthree\n")
	a.ok("read", in{"path": "a", "lines": 1})
	put(t, d, "a", "one\r\ntwo\r\nthree\r\n")
	a.ok("read", in{"path": "a", "start_line": 2})
	a.refused("write", in{"path": "a", "content": "short"}, "only a part of it")

	a.ok("read", in{"path": "a", "lines": 1}, "Lines end in CRLF")
	a.ok("read", in{"path": "a", "start_line": 3}, "Lines end in CRLF")
	a.refused("write", in{"path": "a", "content": "short"}, "only a part of it")
	a.ok("read", in{"path": "a", "rev": old.Rev}, "earlier version")
	a.ok("read", in{"path": "a", "start_line": 2, "lines": 1}, "Lines end in CRLF")
	a.refused("write", in{"path": "a", "content": "short"}, "only a part of it")
	a.ok("read", in{"path": "a", "start_line": 3, "lines": 1}, "Lines end in CRLF")
	a.ok("write", in{"path": "a", "content": "short"}, "Saved a")
}
