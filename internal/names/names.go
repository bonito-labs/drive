// Package names decides which names a drive can hold and which files stay on
// the machine that made them.
package names

import (
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/bonito-labs/drive/internal/api"
)

const (
	MaxName = 255
	MaxPath = 4096
)

// Clean checks a drive path and returns it in NFC. Drive paths are relative,
// slash separated and never contain "." or "..".
func Clean(p string) (string, error) {
	if !utf8.ValidString(p) {
		return "", api.Errorf(api.CodeBadName, "File names must be valid UTF-8.")
	}
	p = norm.NFC.String(p)
	if len(p) > MaxPath {
		return "", api.Errorf(api.CodeBadName, "That path is longer than %d bytes.", MaxPath)
	}
	for part := range strings.SplitSeq(p, "/") {
		if err := checkName(part); err != nil {
			return "", err
		}
	}
	return p, nil
}

// TooLong refuses to put an entry where a path would be longer than MaxPath.
func TooLong(name string) *api.Error {
	return api.Errorf(api.CodeBadName, "Putting %s there would make a path longer than %d bytes. Choose a place with a shorter path, or shorten the names inside it first.", name, MaxPath)
}

func checkName(name string) error {
	switch {
	case name == "":
		return api.Errorf(api.CodeBadName, "Paths need a name between slashes, with no slash at either end.")
	case name == "." || name == "..":
		return api.Errorf(api.CodeBadName, "Paths cannot contain %q.", name)
	case len(name) > MaxName:
		return api.Errorf(api.CodeBadName, "One name in that path is longer than %d bytes.", MaxName)
	case strings.ContainsFunc(name, unicode.IsControl):
		return api.Errorf(api.CodeBadName, "File names cannot contain control characters.")
	case strings.ContainsFunc(name, misleading):
		return api.Errorf(api.CodeBadName, "File names cannot contain line breaks or marks that turn text around.")
	}
	return nil
}

// misleading are the line breaks outside the control characters, and the marks
// that make a name read as another one.
func misleading(r rune) bool {
	return r == 0x2028 || r == 0x2029 || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
}

// Line is Text without line breaks and tabs.
func Line(s string) string { return strings.NewReplacer("\n", "", "\t", "").Replace(Text(s)) }

// Text takes characters out of a message that could disturb where it is shown.
func Text(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) || misleading(r) {
			return -1
		}
		return r
	}, s)
}

// Fold returns the key two sibling names must not share, so that a drive can be
// opened on case-insensitive disks.
func Fold(name string) string {
	return norm.NFD.String(cases.Fold().String(norm.NFD.String(name)))
}

var localNames = map[string]bool{
	".git": true, ".hg": true, ".svn": true, ".jj": true,
	"node_modules": true, ".venv": true, "venv": true, "__pycache__": true, "target": true,
	".ds_store": true, "thumbs.db": true, "desktop.ini": true,
	".cc-writes":      true, // where Claude Code stages a file, in the folder it works in
	".spotlight-v100": true, ".trashes": true, ".fseventsd": true, ".temporaryitems": true,
	".documentrevisions-v100": true, ".apdisk": true,
}

// Local reports whether a path stays on this machine: version control data,
// installed dependencies, environment files and system clutter.
func Local(p string) bool {
	for part := range strings.SplitSeq(p, "/") {
		folded := strings.ToLower(part)
		if localNames[folded] || Repository(part) || strings.HasPrefix(part, "._") || strings.HasPrefix(part, ".nfs") ||
			folded == ".env" || (strings.HasPrefix(folded, ".env.") && folded != ".env.example") {
			return true
		}
	}
	return false
}

// Within reports whether p is prefix itself or below it. An empty prefix holds everything.
func Within(p, prefix string) bool {
	return prefix == "" || p == prefix || strings.HasPrefix(p, prefix+"/")
}

// Split returns the folder and name of a clean path.
func Split(p string) (folder, name string) {
	folder, name = path.Split(p)
	return strings.TrimSuffix(folder, "/"), name
}

// Glob compiles a pattern: * and ? stay inside one name, ** crosses folders and
// [..] is a character class. A pattern without a slash matches names at any depth.
func Glob(pattern string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	if !strings.Contains(pattern, "/") {
		b.WriteString("(?:.*/)?")
	}
	for i := 0; i < len(pattern); i++ {
		rest := pattern[i:]
		switch {
		case strings.HasPrefix(rest, "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(rest, "**"):
			b.WriteString(".*")
			i++
		case rest[0] == '*':
			b.WriteString("[^/]*")
		case rest[0] == '?':
			b.WriteString("[^/]")
		case rest[0] == '[' && strings.Contains(rest, "]"):
			end := strings.IndexByte(rest, ']')
			class := strings.ReplaceAll(rest[1:end], `\`, `\\`)
			if class != "" && (class[0] == '!' || class[0] == '^') {
				class = "^/" + class[1:]
			}
			b.WriteString("[" + class + "]")
			i += end
		default:
			_, size := utf8.DecodeRuneInString(rest)
			b.WriteString(regexp.QuoteMeta(rest[:size]))
			i += size - 1
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile("(?s)" + b.String())
	if err != nil {
		return nil, api.Errorf(api.CodeInvalid, "That file pattern is not valid: %s", pattern)
	}
	return re, nil
}

// FileGlob narrows a search to one file without overriding the pattern that was
// asked for.
func FileGlob(path, glob string) string {
	if glob != "" {
		re, err := Glob(glob)
		if err != nil {
			return glob // Let the server report invalid patterns in its usual order.
		}
		if !re.MatchString(path) {
			return "/" // No file has this path. The server still checks the search.
		}
	}
	quoted := strings.NewReplacer("*", "[*]", "?", "[?]", "[", "[[]").Replace(path)
	if !strings.Contains(path, "/") {
		// A slashless glob matches at every depth. A trailing **/ anchors
		// it at the root and can only match zero folders at the end of a file.
		quoted += "**/"
	}
	return quoted
}

// Conflict names the copy that keeps content which could not be merged. Try n
// from 1 until the name is free.
func Conflict(name, who, day string, n int) string {
	stem, ext := name, path.Ext(name)
	if ext != name && len(ext) <= 32 {
		stem = strings.TrimSuffix(name, ext)
	} else {
		ext = ""
	}
	who = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '/' || r == ':' || unicode.IsControl(r) || misleading(r) {
			return -1
		}
		return r
	}, who))
	// Removing a mark can bring a base letter and a combining accent together.
	who = norm.NFC.String(who)
	for len(who) > 100 {
		_, size := utf8.DecodeLastRuneInString(who)
		who = who[:len(who)-size]
	}
	note := " (conflict " + who + " " + day + ")"
	if n > 1 {
		note = fmt.Sprintf(" (conflict %s %s %d)", who, day, n)
	}
	for len(stem)+len(note)+len(ext) > MaxName {
		_, size := utf8.DecodeLastRuneInString(stem)
		if size == 0 {
			break
		}
		stem = stem[:len(stem)-size]
	}
	return stem + note + ext
}

// ConflictIn is the path of a conflict copy whose usual name makes the path too
// long, with more cut off the name. It reports false where the usual name fits,
// or where cutting cannot help.
func ConflictIn(folder, name, who, day string, n int) (string, bool) {
	at := func(name string) string { return strings.TrimPrefix(folder+"/"+Conflict(name, who, day, n), "/") }
	p := at(name)
	if len(p) <= MaxPath {
		return "", false
	}
	if _, err := Clean(p); err == nil {
		return "", false
	}
	stem, ext := name, path.Ext(name)
	if ext != name && len(ext) <= 32 {
		stem = strings.TrimSuffix(name, ext)
	} else {
		ext = ""
	}
	for len(p) > MaxPath {
		_, size := utf8.DecodeLastRuneInString(stem)
		if stem = stem[:len(stem)-size]; stem == "" {
			return "", false
		}
		p = at(stem + ext)
	}
	_, err := Clean(p)
	return p, err == nil
}
