package merge

import (
	"os"
	"testing"
)

// Exercise the package.json rules under the original filename.
func TestOrderSensitiveAppends(t *testing.T) {
	for _, tc := range []struct{ fixture, name string }{
		{"priority/exports.json", "package.json"},
		{"priority/first-match.json", "package.json"},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			data, err := os.ReadFile("testdata/" + tc.fixture + ".txt")
			if err != nil {
				t.Fatal(err)
			}
			s, err := parseSample(tc.name, string(data))
			if err != nil {
				t.Fatal(err)
			}
			base, a, b := []byte(s.versions[inBase]), []byte(s.versions[inOurs]), []byte(s.versions[inTheirs])
			for order := range 2 {
				got, why := merge(s.name, base, a, b)
				if why == broken || why == tooLarge || (why != "") != s.refuse || string(got) != s.expected {
					t.Errorf("order %d: got %q (%s), want %q, refuse %t", order, got, why, s.expected, s.refuse)
				}
				a, b = b, a
			}
		})
	}
}
