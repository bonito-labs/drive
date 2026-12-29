package names

import (
	"strings"
	"testing"
)

func TestConflictIn(t *testing.T) {
	const day = "2026-12-26"
	folder := func(size int) string { return strings.Repeat("d", 2-size%2) + strings.Repeat("/d", (size-1)/2) }
	for _, name := range []string{"plan.md", "日本語の計画.txt", ".zshrc", "Makefile", strings.Repeat("é", 120) + ".md", "a." + strings.Repeat("x", 60)} {
		for _, who := range []string{"Ada", "José", "Ada "} {
			for n := 1; n <= 11; n++ {
				usual := Conflict(name, who, day, n)
				for room := 1; room <= 260; room++ {
					in := folder(MaxPath - 1 - room)
					_, err := Clean(in + "/" + usual)
					got, ok := ConflictIn(in, name, who, day, n)
					if !ok {
						continue
					}
					if err == nil {
						t.Fatalf("%q fits in %d bytes and was cut", usual, room)
					}
					if _, err := Clean(got); err != nil || len(got) > MaxPath || !strings.HasPrefix(got, in+"/") || !strings.Contains(got, " (conflict ") {
						t.Fatalf("%q in %d bytes: %q, %v", name, room, got[len(in):], err)
					}
				}
			}
		}
	}
	for room, want := range map[int]string{33: "", 32: "pla (conflict Ada 2026-12-26).md", 30: "p (conflict Ada 2026-12-26).md", 29: ""} {
		in := folder(MaxPath - 1 - room)
		got, ok := ConflictIn(in, "plan.md", "Ada", day, 1)
		if ok != (want != "") || ok && got != in+"/"+want {
			t.Errorf("%d bytes: %q, %v, want %q", room, got, ok, want)
		}
	}
}
