package mcp

import (
	"context"
	"encoding/base64"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

const (
	firstText  = "finish: matte\n\nquantity: 400\n"
	secondText = "finish: gloss\n\nquantity: 75\n"
	savedText  = "finish: foil\n\nquantity: 400\n"
)

func fileWriters() (person, writer api.Drive) {
	m := apitest.NewMem("test")
	return m.Open(ada), m.Open(bot)
}

func commit(t *testing.T, d api.Drive, ops ...api.Op) []api.OpResult {
	t.Helper()
	for i, op := range ops {
		if op.Kind == api.OpMove || op.Kind == api.OpDelete {
			e, err := d.Stat(t.Context(), op.Path)
			if err != nil {
				t.Fatal(err)
			}
			ops[i].Base = e.Rev
		}
	}
	done, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: ops})
	if err != nil {
		t.Fatal(err)
	}
	return done.Results
}

func moveOp(from, to string) api.Op { return api.Op{Kind: api.OpMove, Path: from, To: to} }

func putOp(p, text string) api.Op {
	return api.Op{Kind: api.OpPut, Path: p, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}
}

// paths lists every file, to show that no save made another one.
func paths(t *testing.T, d api.Drive) string {
	t.Helper()
	page, err := d.List(t.Context(), api.ListOptions{Recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, e := range page.Entries {
		if e.Kind == api.File {
			all = append(all, e.Path)
		}
	}
	return strings.Join(all, " ")
}

var shownID = regexp.MustCompile(`File ID (\S+)\.`)

// readID reads a file through the tool and returns the ID that the answer gives.
func readID(t *testing.T, a agent, args in) string {
	t.Helper()
	got := a.ok("read", args)
	m := shownID.FindAllStringSubmatch(got, -1)
	if len(m) != 1 {
		t.Fatalf("read %v gives %d file IDs:\n%s", args, len(m), got)
	}
	return m[0][1]
}

// Both files are from one commit, and moving a folder leaves the revs in it alone.
func TestWriteWithFileIDAfterFoldersTookTurns(t *testing.T) {
	for _, during := range []bool{false, true} {
		for _, rev := range []string{"current", "older"} {
			name := map[bool]string{false: "before the save", true: "during the save"}[during] + ", rev " + rev
			t.Run(name, func(t *testing.T) {
				d, w := fileWriters()
				made := commit(t, d, putOp("a/x.txt", firstText), putOp("b/x.txt", secondText))
				first, second := made[0].Entry, made[1].Entry
				want(t, first.Rev, second.Rev)
				commit(t, d, moveOp("a", "cur"))
				r := &racing{Drive: w}
				a := connect(t, r)
				id := readID(t, a, in{"path": "cur/x.txt"})
				want(t, id, first.ID)
				one, two := firstText, secondText
				if rev == "older" {
					one, two = firstText+"\npaper: cotton\n", secondText+"\npaper: linen\n"
					put(t, d, "cur/x.txt", one)
					put(t, d, "b/x.txt", two)
				}
				swap := func() { commit(t, d, moveOp("cur", "old"), moveOp("b", "cur")) }
				if during {
					r.before = swap
				} else {
					swap()
				}
				a.refused("write", in{"path": "cur/x.txt", "content": savedText, "rev": first.Rev, "file_id": id}, "old/x.txt")
				want(t, content(t, d, "cur/x.txt"), two)
				want(t, content(t, d, "old/x.txt"), one)
				want(t, paths(t, d), "cur/x.txt old/x.txt")

				// Read where the answer points, the save works there.
				at := readID(t, a, in{"path": "old/x.txt"})
				want(t, at, first.ID)
				now, err := d.Stat(t.Context(), "old/x.txt")
				if err != nil {
					t.Fatal(err)
				}
				a.ok("write", in{"path": "old/x.txt", "content": savedText, "rev": now.Rev, "file_id": at}, "Saved old/x.txt")
				want(t, content(t, d, "old/x.txt"), savedText)
				want(t, content(t, d, "cur/x.txt"), two)
			})
		}
	}
}

func TestWriteWithFileIDSaves(t *testing.T) {
	d, w := fileWriters()
	r := &racing{Drive: w}
	a := connect(t, r)
	start := put(t, d, "order.txt", firstText)
	id := readID(t, a, in{"path": "order.txt"})
	save := func(rev int64, text string) in {
		return in{"path": "order.txt", "content": text, "rev": rev, "file_id": id}
	}
	a.ok("write", save(start.Rev, savedText), "Saved order.txt")
	one, _ := d.Stat(t.Context(), "order.txt")
	want(t, one.ID, id)

	a.ok("write", save(one.Rev, "finish: foil\n\nquantity: 500\n"), "Saved order.txt") // again, by the same writer
	two, _ := d.Stat(t.Context(), "order.txt")
	want(t, two.ID, id)

	// Someone else changes another line, before the save and then during it.
	put(t, d, "order.txt", "finish: foil\n\nquantity: 900\n")
	a.ok("write", save(two.Rev, "finish: satin\n\nquantity: 500\n"), "both changes are in it")
	want(t, content(t, d, "order.txt"), "finish: satin\n\nquantity: 900\n")
	three, _ := d.Stat(t.Context(), "order.txt")
	r.before = func() { put(t, d, "order.txt", "finish: satin\n\nquantity: 1400\n") }
	a.ok("write", save(three.Rev, "finish: matte\n\nquantity: 900\n"), "both changes are in it")
	want(t, content(t, d, "order.txt"), "finish: matte\n\nquantity: 1400\n")

	// The same line is still refused, before and during.
	four, _ := d.Stat(t.Context(), "order.txt")
	put(t, d, "order.txt", "finish: matte\n\nquantity: 1\n")
	a.refused("write", save(four.Rev, "finish: matte\n\nquantity: 2\n"), "Not saved", "quantity: 1")
	five, _ := d.Stat(t.Context(), "order.txt")
	r.before = func() { put(t, d, "order.txt", "finish: matte\n\nquantity: 3\n") }
	a.refused("write", save(five.Rev, "finish: matte\n\nquantity: 2\n"), "Not saved", "quantity: 3")
	want(t, content(t, d, "order.txt"), "finish: matte\n\nquantity: 3\n")

	six, _ := d.Stat(t.Context(), "order.txt")
	want(t, six.ID, id)
	binary := save(six.Rev, base64.StdEncoding.EncodeToString([]byte{0, 1, 2}))
	binary["base64"] = true
	a.ok("write", binary, "Saved order.txt")
	want(t, paths(t, d), "order.txt")
}

// A write based on the current revision must not revive a file deleted during the save.
func TestWriteWithFileIDNeverCreates(t *testing.T) {
	for _, tc := range []struct {
		name  string
		gone  api.Op
		reuse bool
		left  string
	}{
		{"deleted", api.Op{Kind: api.OpDelete, Path: "order.txt"}, false, ""},
		{"deleted and replaced", api.Op{Kind: api.OpDelete, Path: "order.txt"}, true, "order.txt"},
		{"moved", moveOp("order.txt", "print.txt"), false, "print.txt"},
		{"moved and replaced", moveOp("order.txt", "print.txt"), true, "order.txt print.txt"},
	} {
		for _, during := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: " before", true: " during"}[during], func(t *testing.T) {
				d, w := fileWriters()
				start := put(t, d, "order.txt", firstText)
				r := &racing{Drive: w}
				a := connect(t, r)
				id := readID(t, a, in{"path": "order.txt"})
				other := func() {
					commit(t, d, tc.gone)
					if tc.reuse {
						put(t, d, "order.txt", firstText) // equal text is not the same file
					}
				}
				if during {
					r.before = other
				} else {
					other()
				}
				a.refused("write", in{"path": "order.txt", "content": savedText, "rev": start.Rev, "file_id": id})
				want(t, paths(t, d), tc.left)
				for _, p := range strings.Fields(tc.left) {
					want(t, content(t, d, p), firstText)
				}
			})
		}
	}
}

func TestWriteRefusesAFileIDItCannotUse(t *testing.T) {
	d, a := pair(t)
	first, second := put(t, d, "a.txt", firstText), put(t, d, "b.txt", secondText)
	readID(t, a, in{"path": "a.txt"})
	readID(t, a, in{"path": "b.txt"})
	for _, tc := range []struct {
		name string
		args in
		says string
	}{
		{"no rev", in{"path": "a.txt", "file_id": first.ID}, "rev"},
		{"negative rev", in{"path": "a.txt", "file_id": first.ID, "rev": -1}, "rev"},
		{"no rev, new path", in{"path": "new.txt", "file_id": first.ID}, "rev"},
		{"new path", in{"path": "new.txt", "file_id": first.ID, "rev": first.Rev}, "gone"},
		{"empty", in{"path": "a.txt", "file_id": "", "rev": first.Rev}, "file_id"},
		{"null", in{"path": "a.txt", "file_id": nil, "rev": first.Rev}, "do not fit write"},
		{"wrong type", in{"path": "a.txt", "file_id": 5, "rev": first.Rev}, "do not fit write"},
		{"unknown", in{"path": "a.txt", "file_id": "ent_none", "rev": first.Rev}, "ent_none"},
		{"of another file", in{"path": "b.txt", "file_id": first.ID, "rev": second.Rev}, "a.txt"},
		{"append with rev", in{"path": "a.txt", "file_id": first.ID, "append": true, "rev": first.Rev}, "without rev"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.args["content"] = savedText
			a.refused("write", tc.args, tc.says)
			want(t, content(t, d, "a.txt"), firstText)
			want(t, content(t, d, "b.txt"), secondText)
			want(t, paths(t, d), "a.txt b.txt")
		})
	}
	a.refused("change", in{"changes": []in{{"action": "write", "path": "a.txt", "content": savedText, "rev": first.Rev, "file_id": first.ID}}}, "do not fit change")
}

func TestReadGivesTheFileIDOfWhatItShows(t *testing.T) {
	d, a := pair(t)
	put(t, d, "text.txt", firstText)
	text := put(t, d, "text.txt", savedText)
	empty := put(t, d, "empty.txt", "")
	image := put(t, d, "dot.png", "\x89PNG\r\n\x1a\n")
	for _, tc := range []struct {
		name, id string
		args     in
	}{
		{"lines", text.ID, in{"path": "text.txt"}},
		{"bytes", text.ID, in{"path": "text.txt", "offset": 3}},
		{"earlier", text.ID, in{"path": "text.txt", "rev": 1}},
		{"since", text.ID, in{"path": "text.txt", "since": 1}},
		{"since now", text.ID, in{"path": "text.txt", "since": 2}},
		{"empty", empty.ID, in{"path": "empty.txt"}},
		{"image", image.ID, in{"path": "dot.png"}},
	} {
		t.Run(tc.name, func(t *testing.T) { want(t, readID(t, a, tc.args), tc.id) })
	}
}

// swapping lets another writer in between finding a file and opening it.
type swapping struct {
	api.Drive
	before func()
}

func (s *swapping) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	if f := s.before; f != nil {
		s.before = nil
		f()
	}
	return s.Drive.Manifest(ctx, id, rev)
}

func TestReadDuringASwapGivesTheFileIDOfItsText(t *testing.T) {
	d, w := fileWriters()
	made := commit(t, d, putOp("cur/x.txt", firstText), putOp("b/x.txt", secondText))
	s := &swapping{Drive: w, before: func() { commit(t, d, moveOp("cur", "old"), moveOp("b", "cur")) }}
	a := connect(t, s)
	got := a.ok("read", in{"path": "cur/x.txt"}, "quantity: 400", "File ID "+made[0].Entry.ID+".")
	want(t, strings.Contains(got, made[1].Entry.ID), false)
	a.refused("write", in{"path": "cur/x.txt", "content": savedText, "rev": made[0].Entry.Rev, "file_id": made[0].Entry.ID}, "old/x.txt")
	want(t, content(t, d, "cur/x.txt"), secondText)
}

func TestFileIDIsOptionalForReadWriteAndEdit(t *testing.T) {
	_, w := fileWriters()
	r, err := connect(t, w).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range r.Tools {
		schema := tool.InputSchema.(map[string]any)
		_, has := schema["properties"].(map[string]any)["file_id"]
		want(t, has, tool.Name == "write" || tool.Name == "edit" || tool.Name == "read")
		required, _ := schema["required"].([]any)
		want(t, slices.Contains(required, any("file_id")), false)
		if tool.Name == "read" {
			want(t, slices.Contains(required, any("path")), false)
		}
		if tool.Name == "change" {
			changes := schema["properties"].(map[string]any)["changes"].(map[string]any)
			item := changes["items"].(map[string]any)
			_, has := item["properties"].(map[string]any)["file_id"]
			want(t, has, true)
			required, _ := item["required"].([]any)
			want(t, slices.Contains(required, any("file_id")), false)
		}
	}
}
