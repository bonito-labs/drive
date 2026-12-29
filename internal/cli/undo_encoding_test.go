package cli

import (
	"encoding/binary"
	"os"
	"strings"
	"testing"
	"unicode/utf16"
)

// Windows PowerShell 5.1 redirects native output to UTF-16LE with a BOM.
func powershellReview(s string) string {
	data := []byte{0xff, 0xfe}
	for _, unit := range utf16.Encode([]rune(strings.TrimSuffix(s, "\n") + "\r\n")) {
		data = binary.LittleEndian.AppendUint16(data, unit)
	}
	return string(data)
}

func TestUndoApplyReviewPowerShell(t *testing.T) {
	for name, encode := range map[string]func(string) string{
		"redirect": powershellReview,
		"utf8":     func(s string) string { return "\ufeff" + s },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.write("caf\u00e9-\U0001f41f.md", "one")
			preview := undoJSON(t, r, "1")
			for _, changed := range []string{
				encode(strings.Replace(preview, "caf", "tea", 1)),
				encode(strings.Replace(preview, `"seqs":`, `"seqs":[],"seqs":`, 1)),
				encode(preview + preview),
				encode("\ufeff" + preview),
				" " + encode(preview),
				encode(preview) + "\x00",
			} {
				if status, out, _ := r.cli(changed, "undo", "--apply-review", "-"); status != ExitUsage || out != "" || r.seq() != 1 {
					t.Fatalf("accepted a changed preview: %d %q", status, out)
				}
			}
			if status, _, msg := r.cli(encode(preview), "undo", "--apply-review", "-"); status != 0 || r.seq() != 2 {
				t.Fatalf("unchanged preview: %d %q", status, msg)
			}
			if status, out, _ := r.cli(encode(preview), "undo", "--apply-review", "-"); status != ExitConflict || out != "" || r.seq() != 2 {
				t.Fatalf("reused stale review: %d %q", status, out)
			}
		})
	}
}

func TestUndoApplyReviewRejectsMalformedUTF16(t *testing.T) {
	r := newRig(t)
	r.write("report-\ufffd.md", "keep")
	preview := powershellReview(undoJSON(t, r, "1"))
	// A lossy decoder would turn either unpaired surrogate into the
	// literal replacement character that was in the original path.
	for _, damaged := range []string{
		strings.Replace(preview, "\xfd\xff", "\x00\xd8", 1),
		strings.Replace(preview, "\xfd\xff", "\x00\xdc", 1),
		preview + "\x00\xd8",
		preview[2:],
	} {
		if status, out, _ := r.cli(damaged, "undo", "--apply-review", "-"); status != ExitUsage || out != "" || r.seq() != 1 {
			t.Fatalf("accepted malformed UTF-16: %d %q", status, out)
		}
	}
	if status, _, msg := r.cli(preview, "undo", "--apply-review", "-"); status != 0 || r.seq() != 2 {
		t.Fatalf("literal replacement character: %d %q", status, msg)
	}
}

func TestDraftReviewPowerShell(t *testing.T) {
	for name, encode := range map[string]func(string) string{
		"redirect": powershellReview,
		"utf8":     func(s string) string { return "\ufeff" + s },
	} {
		t.Run(name, func(t *testing.T) {
			d := newDesk(t)
			const path = "café-🐟.txt"
			d.at("team", path, "before")
			d.ok("draft", "new", "work")
			d.at("team/work", path, "after")
			save := func() string {
				t.Helper()
				file := saveDraftReview(t, d)
				data, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(encode(string(data))), 0600); err != nil {
					t.Fatal(err)
				}
				return file
			}
			file := save()
			d.ok("draft", "drop", "work")
			d.ok("draft", "reopen", "work")
			d.exits(ExitConflict, "review", "draft", "accept", "work", "--yes", "--review", file)
			d.reads("team", path, "before")
			d.ok("draft", "accept", "work", "--yes", "--review", save())
			d.reads("team", path, "after")
		})
	}
}

func TestReviewEncodingLimits(t *testing.T) {
	// Use a small budget to exercise both sides of the 64 MiB limit.
	const limit = 12
	for _, tc := range []struct {
		input string
		want  string
	}{
		{"\ufeff123456789", "123456789"},
		{"\ufeff1234567890", ""},
		{powershellReview("123"), "123\r\n"},
		{powershellReview("1234"), ""},
		{"\xff\xfe" + strings.Repeat("\x71\x67", 4), "東東東東"},
		{"\xff\xfe" + strings.Repeat("\x71\x67", 5), ""},
		{"\ufeff\"\xff\"", ""},
	} {
		data, err := readReviewJSON(strings.NewReader(tc.input), limit)
		if (err != nil) != (tc.want == "") || string(data) != tc.want {
			t.Errorf("read %q: got %q, %v", tc.input, data, err)
		}
	}
}
