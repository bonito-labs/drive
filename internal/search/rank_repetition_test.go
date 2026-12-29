package search_test

import (
	"strconv"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/search"
)

func TestPhraseNeedsEachWordAsOftenAsAsked(t *testing.T) {
	texts := []string{"to be or not to be"}
	for i := range 32 {
		texts = append(texts, "where to be or not today "+strconv.Itoa(i))
	}
	src := newFiles(texts...)
	x := openSmall(t, t.TempDir(), search.Limits{})
	addAll(t, x, src)
	opt := api.SearchOptions{Query: `"to be or not to be"`}
	want := ranked(t, nil, src, opt)
	counted := &countingSource{Source: src}
	got := ranked(t, x, counted, opt)
	if want.Total != 1 || !sameAnswer(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if n := counted.reads.Load(); n > 2 {
		t.Errorf("read %d times, only one file needs a phrase check and a snippet", n)
	}
}
