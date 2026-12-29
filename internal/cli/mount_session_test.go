package cli

import (
	"regexp"
	"testing"
	"time"
)

func TestMountsOfOneSecondGetTheirOwnSessions(t *testing.T) {
	now := time.Date(2026, 12, 27, 1, 25, 6, 0, time.UTC)
	seen := map[string]bool{}
	for range 8 {
		s := folderSession(now)
		if seen[s] || !regexp.MustCompile(`^folder-20261227-012506-[a-z0-9]+$`).MatchString(s) {
			t.Fatalf("%q after %v", s, seen)
		}
		seen[s] = true
	}
}
