package cli

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// A Windows replacement can spell a name that import skips, including
// a whole folder whose contents would otherwise be ordinary files.
func TestExportGeneratedLocalNames(t *testing.T) {
	entries := []api.Entry{
		{Path: ".?card", Kind: api.File},
		{Path: "_._card", Kind: api.File},
		{Path: "node?modules", Kind: api.Folder},
		{Path: "node?modules/log", Kind: api.File},
		{Path: "??pycache??", Kind: api.Folder},
		{Path: "??pycache??/entry", Kind: api.File},
		{Path: ".DS*Store", Kind: api.File},
	}
	items, renamed := localPlan(entries, "", "windows")
	want := []string{
		"_._card", "_ (2)._card", "_node_modules", "_node_modules/log",
		"___pycache__", "___pycache__/entry", "_.DS_Store",
	}
	if len(items) != len(want) || len(renamed) != 5 {
		t.Fatalf("got %d items, renames %q", len(items), renamed)
	}
	for i, it := range items {
		if it.local != want[i] || names.Local(it.local) {
			t.Errorf("%q became %q, want %q", it.entry.Path, it.local, want[i])
		}
	}
	for _, name := range []string{"._card", ".env", "node_modules", "__pycache__"} {
		if got := safeName(name, "windows"); got != name {
			t.Errorf("changed an existing local-only name %q to %q", name, got)
		}
	}
	// A punctuation change must not opt a filtered file into import.
	for _, name := range []string{"._note?", ".env.private?"} {
		if got := safeName(name, "windows"); !names.Local(got) {
			t.Errorf("made %q importable as %q", name, got)
		}
	}
	plain, renamed := localPlan(entries, "", "linux")
	if len(renamed) != 0 || len(plain) != len(entries) {
		t.Errorf("unexpected changes on Linux: %q", renamed)
	}
}

// A device prefix or a numbered suffix can take an otherwise valid
// component past the limit of the disk or of the drive on re-import.
func TestExportGeneratedNameLength(t *testing.T) {
	stem := strings.Repeat("x", 250)
	wide := strings.Repeat("界", 83)
	var entries []api.Entry
	for _, name := range []string{
		stem + "*.txt", stem + "?.txt", stem + "|.txt",
		wide + "?.txt", wide + "|.txt",
		"CON." + strings.Repeat("d", 251),
		"CON." + strings.Repeat("é", 125) + "a",
		".?" + strings.Repeat("z", 253),
		"*." + strings.Repeat("v", 253),
		"?." + strings.Repeat("v", 253),
	} {
		if _, err := names.Clean(name); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, api.Entry{Path: name, Kind: api.File})
	}
	items, renamed := localPlan(entries, "", "windows")
	if len(items) != len(entries) || len(renamed) != len(entries) {
		t.Fatalf("%d items, %d renames, want %d", len(items), len(renamed), len(entries))
	}
	seen := map[string]bool{}
	for _, it := range items {
		name := it.local
		if !utf8.ValidString(name) || len(name) > names.MaxName || names.Local(name) || safeName(name, "windows") != name {
			t.Errorf("cannot round trip %q (%d bytes)", name, len(name))
		}
		if seen[names.Fold(name)] {
			t.Errorf("duplicate %q", name)
		}
		seen[names.Fold(name)] = true
		if strings.HasSuffix(it.entry.Path, ".txt") && !strings.HasSuffix(name, ".txt") {
			t.Errorf("lost the extension of %q", name)
		}
	}
}
