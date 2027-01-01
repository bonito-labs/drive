package connect

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"strings"
)

// document is a parsed config file that can be edited by splicing bytes.
type document interface {
	entry(name string) (any, bool)
	// others is everything but the named entry, for checking an edit.
	others(name string) any
	// text is the source of the named entry, or empty.
	text(name string) string
	// set adds or replaces the entry. parents counts the objects it had to make.
	set(name string, want []field, owned []string) (edits []edit, parents int, err error)
	// remove takes the entry out. parents is how many parent objects to take
	// with it if they end up empty, or -1 when that is not known.
	remove(name string, parents int) []edit
}

// field is one setting of an entry.
type field struct {
	key   string
	value any // string, bool, []string, map[string]string, inline, object or raw
}

type (
	raw    []byte            // source text kept as it was
	inline map[string]string // a TOML inline table
	object []field
)

// edit replaces data[at:end] with text. Edits are in order and do not overlap.
type edit struct {
	at, end int
	text    string
}

func applyEdits(data []byte, edits []edit) []byte {
	var out bytes.Buffer
	last := 0
	for _, e := range edits {
		out.Write(data[last:e.at])
		out.WriteString(e.text)
		last = e.end
	}
	out.Write(data[last:])
	return out.Bytes()
}

// splice takes back one edit: N bytes at At were Old before.
type splice struct {
	At  int    `json:"at"`
	N   int    `json:"n"`
	Old string `json:"old,omitempty"`
}

func sum(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// same reports whether an entry already has the wanted values of the settings
// Connect owns. A missing setting equals an empty one.
func same(have any, want []field, owned []string) bool {
	m, ok := have.(map[string]any)
	if !ok {
		return false
	}
	wanted := map[string]any{}
	for _, f := range want {
		wanted[f.key] = f.value
	}
	for _, k := range owned {
		if !reflect.DeepEqual(canon(m[k]), canon(wanted[k])) {
			return false
		}
	}
	return true
}

// Compare normalized containers directly so TOML scalars stay distinct from strings.
func canon(v any) any {
	switch v := v.(type) {
	case []string:
		list := make([]any, len(v))
		for i, s := range v {
			list[i] = s
		}
		return canon(list)
	case map[string]string:
		m := map[string]any{}
		for k, s := range v {
			m[k] = s
		}
		return canon(m)
	case inline:
		return canon(map[string]string(v))
	case []any:
		if len(v) == 0 {
			return nil
		}
	case map[string]any:
		if len(v) == 0 {
			return nil
		}
	}
	return v
}

func newline(data []byte) string {
	if bytes.Contains(data, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

func lineStart(data []byte, i int) int { return bytes.LastIndexByte(data[:i], '\n') + 1 }

// indentOf is the white space that starts the line holding i.
func indentOf(data []byte, i int) string {
	s := lineStart(data, i)
	e := s
	for e < len(data) && (data[e] == ' ' || data[e] == '\t') {
		e++
	}
	return string(data[s:e])
}

func startsLine(data []byte, i int) bool {
	return strings.TrimLeft(string(data[lineStart(data, i):i]), " \t\ufeff") == ""
}
