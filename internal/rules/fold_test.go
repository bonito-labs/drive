package rules

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/names"
)

func TestFoldMatchesTrimmingEachPart(t *testing.T) {
	for _, p := range []string{
		"", "/", "a//b/", "AGENTS.md", "My Project/.github/Work.Flow.yml",
		"AGENTS.md.", "AGENTS.md ", "src/.codex./config.toml", "src/.codex /config.toml",
		"one. /two . ./three.. ", "a./", ". ..", "./../.../ / . /x", "x/...",
		"Straße/Café.md", "CAFE\u0301. /Straße.", "x.\t/y\u00a0/z\u3002",
	} {
		parts := strings.Split(names.Fold(p), "/")
		for i, part := range parts {
			if short := strings.TrimRight(part, " ."); short != "" {
				parts[i] = short
			}
		}
		if got, want := fold(p), strings.Join(parts, "/"); got != want {
			t.Errorf("fold(%q) = %q, want %q", p, got, want)
		}
	}
}
