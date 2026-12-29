package search

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// The fast extraction must agree with what queries are made of.
func TestAppendTrigrams(t *testing.T) {
	pieces := []string{"a", "B", "c", "\n", "\r", " ", "é", "É", "K", "ſ", "日", "z", "Z", "@", "["}
	r := rand.New(rand.NewPCG(1, 2))
	had := make([]uint64, 1<<24/64)
	for range 3000 {
		var b strings.Builder
		for range r.IntN(40) {
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
		data := []byte(b.String())
		pairs := appendTrigrams(nil, had, data, 0)
		var got []gram
		for _, p := range pairs {
			got = append(got, gram(p>>32))
			had[p>>38] = 0
		}
		slices.Sort(got)
		if want := trigrams(fold(data)); !slices.Equal(got, want) {
			t.Fatalf("%q: got %x, want %x", data, got, want)
		}
	}
}

func TestSortPairs(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	var pairs, spare []uint64
	for doc := range uint64(200) {
		for range 30 {
			pairs = append(pairs, uint64(r.IntN(int(keyLimit))&^0x0ff0f0)<<32|doc)
		}
	}
	want := slices.Clone(pairs)
	slices.Sort(want)
	if got, _ := sortPairs(pairs, spare); !slices.Equal(got, want) {
		t.Fatal("pairs are not ordered by trigram, then document")
	}
}

func BenchmarkAppendTrigrams(b *testing.B) {
	r := rand.New(rand.NewPCG(1, 2))
	words := []string{"func", "return", "the", "index", "search", "error", "if", "nil", "value", "config"}
	var text []byte
	for len(text) < 1<<20 {
		text = append(append(text, words[r.IntN(len(words))]...), " \n"[min(1, r.IntN(10)/9)])
	}
	had := make([]uint64, 1<<24/64)
	var pairs []uint64
	b.SetBytes(int64(len(text)))
	b.Run("bitmap", func(b *testing.B) {
		b.SetBytes(int64(len(text)))
		for b.Loop() {
			pairs = appendTrigrams(pairs[:0], had, text, 0)
			for _, p := range pairs {
				had[p>>38] = 0
			}
		}
	})
	b.Run("sort", func(b *testing.B) {
		b.SetBytes(int64(len(text)))
		for b.Loop() {
			trigrams(fold(text))
		}
	})
}
