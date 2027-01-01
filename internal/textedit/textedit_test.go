package textedit

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestApply(t *testing.T) {
	for _, c := range []struct {
		name, text string
		edits      []Edit
		want       string
		err        any
	}{
		{"one", "a b c", []Edit{{Old: "b", New: "B"}}, "a B c", nil},
		{"all", "x x", []Edit{{Old: "x", New: "y", All: true}}, "y y", nil},
		{"in order", "a", []Edit{{Old: "a", New: "b"}, {Old: "b", New: "c"}}, "c", nil},
		{"crlf", "a\r\nb\r\nc\r\n", []Edit{{Old: "a\nb", New: "A\nB"}}, "A\r\nB\r\nc\r\n", nil},
		{"crlf from one line", "a\r\nb\r\n", []Edit{{Old: "a", New: "a\nx"}}, "a\r\nx\r\nb\r\n", nil},
		{"crlf explicit replacement", "a\r\nb\r\n", []Edit{{Old: "\nb", New: "\r\nB"}}, "a\r\nB\r\n", nil},
		{"crlf explicit replacement all", "a\r\nb\r\nb", []Edit{{Old: "\nb", New: "\r\nB", All: true}}, "a\r\nB\r\nB", nil},
		{"explicit line ending conversion", "a\r\nb", []Edit{{Old: "\r\n", New: "\n"}}, "a\nb", nil},
		{"mixed line ends", "a\r\nb\n", []Edit{{Old: "a", New: "a\nx"}}, "a\nx\r\nb\n", nil},
		{"empty file", "", []Edit{{New: "hi"}}, "hi", nil},
		{"empty old", "x", []Edit{{New: "hi"}}, "", "The old text is empty. Give the text to replace."},
		{"same after CRLF normalization", "a\r\nb", []Edit{{Old: "a\nb", New: "a\r\nb"}}, "", "The old and new text are the same."},
		{"same", "x", []Edit{{Old: "x", New: "x"}}, "", "The old and new text are the same."},
		{"twice", "k\nz\nk\n", []Edit{{Old: "k", New: "j"}}, "", &AmbiguousError{Index: 0, Count: 2, Lines: []int{1, 3}}},
		{"overlap", "ababa", []Edit{{Old: "aba", New: "x"}}, "", &AmbiguousError{Count: 2, Lines: []int{1, 1}, overlap: true}},
		{"overlap all", "ababa", []Edit{{Old: "aba", New: "x", All: true}}, "xba", nil},
		{"same on overlap", "aaa", []Edit{{Old: "aa", New: "aa"}}, "", "The old and new text are the same."},
		{"overlap after edit", "x\naaaa\naa", []Edit{{Old: "x", New: "y"}, {Old: "aa", New: "b"}}, "",
			&AmbiguousError{Index: 1, Count: 4, Lines: []int{2, 2, 2, 3}, overlap: true}},
		{"interrupted run", "éééé\nééé", []Edit{{Old: "éé", New: "b"}}, "",
			&AmbiguousError{Count: 5, Lines: []int{1, 1, 1, 2, 2}, overlap: true}},
		{"overlap crlf", "order\r\nquantity: 1400\r\nquantity: 1400\r\n", []Edit{{Old: "\nquantity: 1400\n", New: "\nquantity: 400\n"}}, "",
			&AmbiguousError{Count: 2, Lines: []int{1, 2}, overlap: true}},
		{"overlap crlf fallback", "one\ntwo\r\na\r\na\r\n", []Edit{{Old: "\na\n", New: "x"}}, "",
			&AmbiguousError{Count: 2, Lines: []int{2, 3}, overlap: true}},
		{"overlap crlf all", "one\r\na\r\na\r\n", []Edit{{Old: "\na\n", New: "\nb\n", All: true}}, "one\r\nb\r\na\r\n", nil},
		{"second missing", "a", []Edit{{Old: "a", New: "b"}, {Old: "zz", New: "y"}}, "",
			&NotFoundError{Index: 1, Hint: "Read the file again and copy the text exactly."}},
		{"longer quantity", "order: 1187\nquantity: 14000\nfinish: foil\n", []Edit{{Old: "\nquantity: 1400\n", New: "\nquantity: 400\n"}}, "",
			&NotFoundError{Hint: "Read the file again and copy the text exactly."}},
		{"longer label", "order\r\nprequantity: 1400\r\n", []Edit{{Old: "\nquantity: 1400\n", New: "x"}}, "",
			&NotFoundError{Hint: "Read the file again and copy the text exactly."}},
		{"unicode boundary", "数量: 14000", []Edit{{Old: "数量: 1400\u00a0", New: "x"}}, "",
			&NotFoundError{Hint: "Read the file again and copy the text exactly."}},
		{"field spacing", "order\r\n数量:\u20031400\r\n", []Edit{{Old: "\n数量: 1400\n", New: "x"}}, "",
			&NotFoundError{Hint: "It differs only in spaces or line endings, at line 2. Copy it exactly."}},
		{"file edges", "quantity: 1400", []Edit{{Old: "\nquantity: 1400\n", New: "x"}}, "",
			&NotFoundError{Hint: "It differs only in spaces or line endings, at line 1. Copy it exactly."}},
		{"substring spacing", "abc  def", []Edit{{Old: "bc d", New: "x"}}, "",
			&NotFoundError{Hint: "It differs only in spaces or line endings. Copy it exactly."}},
		{"literal prefix", "quantity: 14000\r\n", []Edit{{Old: "1400", New: "400"}}, "quantity: 4000\r\n", nil},
		{"repeated header", "order: 8\nitem: foil\nquantity: 14000\norder: 9\nitem: foil\nquantity:\t1400\n",
			[]Edit{{Old: "item: foil\nquantity: 1400\n", New: "item: foil\nquantity: 400\n"}}, "",
			&NotFoundError{Hint: "It differs only in spaces or line endings. Copy it exactly."}},
		{"indent", "one\n\tif x {\n", []Edit{{Old: "    if  x {", New: "y"}}, "",
			&NotFoundError{Hint: "It differs only in spaces or line endings, at line 2. Copy it exactly."}},
		{"near", "one\n  two\nthree\n", []Edit{{Old: "\ntwo\nfour", New: "y"}}, "",
			&NotFoundError{Hint: "The closest line is 2. Read the file again and copy the text exactly."}},
	} {
		got, err := Apply(c.text, c.edits)
		var shown any
		var missing *NotFoundError
		var many *AmbiguousError
		switch {
		case errors.As(err, &missing):
			shown = missing
		case errors.As(err, &many):
			shown = many
		case err != nil:
			shown = err.Error()
		}
		if got != c.want || !reflect.DeepEqual(shown, c.err) {
			t.Errorf("%s: %q, %#v", c.name, got, shown)
		}
	}
}

func TestManyOverlappingMatches(t *testing.T) {
	text := strings.Repeat("a\n", 1<<18)
	old := text[:1<<15]
	got, err := Apply(text, []Edit{{Old: old, New: "b"}})
	var many *AmbiguousError
	if got != "" || !errors.As(err, &many) || many.Count != (len(text)-len(old))/2+1 || len(many.Lines) != maxLines {
		t.Fatalf("got %d bytes, %v", len(got), err)
	}
	for i, line := range many.Lines {
		if line != i+1 {
			t.Fatalf("lines %v", many.Lines)
		}
	}
	if msg := err.Error(); !strings.Contains(msg, "and more") || !strings.Contains(msg, "overlap") || strings.Contains(msg, "replace all") {
		t.Fatalf("misleading advice: %s", msg)
	}
}

func FuzzApply(f *testing.F) {
	f.Add("a b c", "b", "B")
	f.Add("a\r\nb", "a\nb", "x")
	f.Add("aaa", "aa", "")
	f.Fuzz(func(t *testing.T, text, old, replacement string) {
		got, err := Apply(text, []Edit{{Old: old, New: replacement}})
		if at := strings.Index(text, old); !usesCRLF(text) && old != "" && old != replacement && at >= 0 {
			if at != strings.LastIndex(text, old) {
				var many *AmbiguousError
				if !errors.As(err, &many) {
					t.Fatalf("expected ambiguous edit, got %q, %v", got, err)
				}
			} else if want := strings.Replace(text, old, replacement, 1); err != nil || got != want {
				t.Fatalf("got %q, %v; want %q", got, err, want)
			}
		}
		if err != nil && got != "" {
			t.Fatalf("text returned with %v", err)
		}
	})
}
