package mcp

import (
	"strings"
	"testing"
)

func TestNumberedReplacesEmbeddedNUL(t *testing.T) {
	var b strings.Builder
	numbered(&b, 7, ":", "before\x00after\r")
	if got, want := b.String(), "7:\tbefore\uFFFDafter\n"; got != want {
		t.Fatalf("numbered output = %q, want %q", got, want)
	}
}
