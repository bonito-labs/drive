package mcp

import (
	"strings"
	"testing"
)

func TestReadLongLinePreviewIsPartial(t *testing.T) {
	d, a := pair(t)
	text := "{\"body\":\"" + strings.Repeat("x", 256<<10) + "\"}\n"
	e := put(t, d, "wide.json", text)
	a.ok("read", in{"path": "wide.json"}, "read them with offset")
	a.refused("write", in{"path": "wide.json", "content": "{}"}, "only a part of it")
	want(t, content(t, d, "wide.json") == text, true)
	a.ok("write", in{"path": "wide.json", "content": "{}", "rev": e.Rev}, "Saved wide.json")

	put(t, d, "fits.txt", strings.Repeat("x", maxLine)+"\n")
	a.ok("read", in{"path": "fits.txt"})
	a.ok("write", in{"path": "fits.txt", "content": "short"}, "Saved fits.txt")
}
