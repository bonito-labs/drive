package cli

import (
	"testing"
	"time"
)

func TestLifetime(t *testing.T) {
	for text, want := range map[string]time.Duration{"30d": 720 * time.Hour, "90m": 90 * time.Minute, "0d": 0, "d": -1, "-1d": -1, "1.5d": -1, "": -1, "none": -1, "99999999d": -1} {
		var l lifetime
		err := l.Set(text)
		if (err != nil) != (want < 0) || err == nil && time.Duration(l) != want {
			t.Errorf("%q: %v %v", text, time.Duration(l), err)
		}
	}
}
