package search

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
)

func TestLongGrepExcerpts(t *testing.T) {
	// Put both edges of the excerpt among multibyte characters.
	pad := strings.Repeat("\u65e5", api.MaxLine)
	for _, tc := range []struct{ pattern, body string }{
		{"(FAILED|TIMEOUT)", "TIMEOUT" + pad + "FAILED"},
		{"(TIME|TIMEOUT)", "TIMEOUT"},
		{"x(TIMEOUT)", "xTIMEOUT"},
		{"(FAILED)|TIMEOUT", "TIMEOUT" + pad + "FAILED"},
		{"(?i)(failed|timeout)", "TiMeOuT" + pad + "FAILED"},
		{"(?i)(kilo)", "\u212Ailo" + pad + "KILO"},
		{"(?i)(skip)", "\u017Fkip" + pad + "SKIP"},
		{"(x).*TIMEOUT", "x" + pad + "TIMEOUT"},
		{"\\b(TIMEOUT)", "xTIMEOUT" + pad + " TIMEOUT"},
		{"(TIMEOUT)$", "TIMEOUT" + pad + "TIMEOUT"},
	} {
		p, err := compile(api.GrepOptions{Pattern: tc.pattern})
		if err != nil {
			t.Fatal(err)
		}
		line := pad + tc.body
		if !strings.HasSuffix(tc.pattern, "$") {
			line += pad
		}
		text := []byte("earlier\r\n" + pad + "\r\n" + line + "\r\n" + pad)
		pos := p.re.FindStringSubmatchIndex(line)
		if pos == nil {
			t.Fatal(tc.pattern)
		}
		excerpt, cut := api.CutLine(line, pos[0])
		context, _ := api.CutLine(pad, 0)
		want := []api.Match{{Line: 3, Text: excerpt, Cut: cut, Before: []string{context}, After: []string{context}}}
		got, _, ok := p.scan(text, 2, 1, 1, newDFA(p.prog))
		if !ok || !reflect.DeepEqual(got, want) || !utf8.ValidString(got[0].Text) {
			t.Errorf("%q: wrong excerpt or context", tc.pattern)
		}
		key := ""
		if pos[2] >= 0 {
			key = line[pos[2]:pos[3]]
		}
		counts, ok := p.count(text, "file", newDFA(p.prog))
		if !ok || !reflect.DeepEqual(counts, map[string]int{key: 1}) {
			t.Errorf("%q: got %v, want one %q", tc.pattern, counts, key)
		}
	}
}
