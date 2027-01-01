package search

import (
	"fmt"
	"strings"
	"testing"
)

func TestQueryLongExcludedName(t *testing.T) {
	name := "first" + strings.Repeat("_middle", maxSeq-1) + "_last"
	q, err := parse("target -" + name)
	if err != nil {
		t.Fatal(err)
	}
	// Spaces force the phrase check instead of matching the joined term.
	counts := make([]uint32, q.width())
	r := reader{q: q}
	r.count([]byte("target "+strings.ReplaceAll(name, "_", " ")), counts)
	if yes, _ := q.answers(counts[:len(q.terms)], counts[len(q.terms):]); yes {
		t.Fatal("the consecutive parts of the excluded name were ignored")
	}
	clear(counts)
	r.count([]byte("target "+strings.ReplaceAll(strings.TrimSuffix(name, "_last"), "_", " ")+" different"), counts)
	if yes, _ := q.answers(counts[:len(q.terms)], counts[len(q.terms):]); !yes {
		t.Fatal("a shared prefix excluded a different name")
	}
}

func TestQueryRejectedClauseLeavesRoom(t *testing.T) {
	var b strings.Builder
	for i := 0; i < maxTerms-1; i++ {
		fmt.Fprintf(&b, "word%d ", i)
	}
	b.WriteString(`"too many" target`)
	q, err := parse(b.String())
	if err != nil {
		t.Fatal(err)
	}
	if len(q.wanted) != maxTerms || q.terms[maxTerms-1] != hashWord([]byte("target")) {
		t.Fatal("an unaccepted phrase consumed the last term slot")
	}
}

func TestQueryRepeatedQuotedFiller(t *testing.T) {
	for _, query := range []string{`"the" the`, `the "the"`} {
		q, err := parse(query)
		if err != nil {
			t.Fatal(err)
		}
		if len(q.scoring) != 1 {
			t.Errorf("%q: the spare word disabled scoring of the quoted word", query)
		}
	}
}
