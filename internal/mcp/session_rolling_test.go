package mcp

import "testing"

func TestSessionLateWriteResultsPreserveNewerRead(t *testing.T) {
	for name, finish := range map[string]func(*session){
		"write":  func(s *session) { s.wrote("file", 2) },
		"move":   func(s *session) { s.follow("file", 2) },
		"diff":   func(s *session) { s.moveTo("file", 2, true) },
		"notice": func(s *session) { s.told("file", 2) },
	} {
		t.Run(name, func(t *testing.T) {
			s := newSession("test", "")
			s.sawLines("file", 3, 1, 5, false, endingLF)
			finish(s)
			if got := s.seen("file"); got != (view{rev: 3, next: 5, endings: endingLF}) {
				t.Fatalf("newer partial read changed to %+v", got)
			}
			s.sawLines("file", 3, 5, 9, true, endingLF)
			if got := s.whole("file"); got != 3 {
				t.Fatalf("whole revision after last page = %d, want 3", got)
			}
		})
	}
}
