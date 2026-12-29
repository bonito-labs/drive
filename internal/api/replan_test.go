package api

import "testing"

func TestReplanCovers(t *testing.T) {
	ops := []Op{{Kind: OpMkdir}, {Kind: OpPut, ID: "file", Base: 1}, {Kind: OpMove}}
	w := SaveWithdrawal{Obsolete: []int{1, 2, 3}}
	if w.Covers(ops) {
		t.Fatal("ordinary withdrawal must still require new files")
	}
	w.Replan = true
	if !w.Covers(ops) {
		t.Fatal("all operations were superseded")
	}
	for _, list := range [][]int{{1, 2}, {1, 1, 3}, {2, 1, 3}, {1, 2, 4}} {
		w.Obsolete = list
		if w.Covers(ops) {
			t.Fatalf("incomplete withdrawal: %v", list)
		}
	}
	w.Obsolete = []int{1, 2, 3}
	for _, kind := range []OpKind{OpDelete, OpRestore, OpExpect, "unknown"} {
		ops[2].Kind = kind
		if w.Covers(ops) {
			t.Fatalf("withdrew %s", kind)
		}
	}
}
