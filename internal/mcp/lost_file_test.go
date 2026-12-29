package mcp

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestWriteWhileTheFileMovesOutOfReach(t *testing.T) {
	for _, reuse := range []bool{false, true} {
		m := apitest.NewMem("test")
		d := m.Open(ada)
		file := put(t, d, "team/x.txt", firstText)
		limited := bot
		limited.Prefix = "team"
		r := &racing{Drive: m.Open(limited), before: func() {
			commit(t, d, moveOp("team/x.txt", "private/x.txt"))
			if reuse {
				put(t, d, "team/x.txt", secondText)
			}
		}}
		got := connect(t, r).refused("write", in{"path": "team/x.txt", "content": savedText, "rev": file.Rev}, "team/x.txt was moved, deleted or replaced")
		want(t, strings.Contains(got, "private"), false)
		want(t, content(t, d, "private/x.txt"), firstText)
	}
}

// The file at the path now is not a later rev of the one that was read.
func TestWriteWhileTheFileIsReplaced(t *testing.T) {
	m := apitest.NewMem("test")
	d := m.Open(ada)
	file := put(t, d, "x.txt", firstText)
	put(t, d, "x.txt", firstText+"\npaper: cotton\n")
	r := &racing{Drive: m.Open(bot), before: func() {
		commit(t, d, api.Op{Kind: api.OpDelete, Path: "x.txt"})
		put(t, d, "x.txt", secondText)
	}}
	got := connect(t, r).refused("write", in{"path": "x.txt", "content": savedText, "rev": file.Rev}, "x.txt was deleted or moved")
	if strings.Contains(got, "redo your change with rev") {
		t.Fatalf("points at the other file:\n%s", got)
	}
	want(t, content(t, d, "x.txt"), secondText)
}
