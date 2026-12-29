package connect

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

type jsonValue struct {
	start, end int
	kind       byte // {, [, ", or 0 for a number, true, false or null
	members    []*jsonMember
	items      []*jsonValue
	str        string
}

type jsonMember struct {
	key      string
	keyStart int
	keyEnd   int
	val      *jsonValue
	comma    int // offset of the comma after it, or -1
}

func (v *jsonValue) get(key string) *jsonMember {
	if v != nil {
		for _, m := range v.members {
			if m.key == key {
				return m
			}
		}
	}
	return nil
}

type jsonParser struct {
	data   []byte
	pos    int
	strict bool
	depth  int
}

type syntaxError struct {
	line int
	what string
}

func (e *syntaxError) Error() string { return fmt.Sprintf("line %d: %s", e.line, e.what) }

func errAt(data []byte, pos int, what string) error {
	return &syntaxError{1 + bytes.Count(data[:min(pos, len(data))], []byte("\n")), what}
}

func (p *jsonParser) fail(what string) error { return errAt(p.data, p.pos, what) }

// space skips white space and, unless strict, comments.
func (p *jsonParser) space() error {
	for p.pos < len(p.data) {
		switch c := p.data[p.pos]; {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			p.pos++
		case c == '/' && !p.strict && bytes.HasPrefix(p.data[p.pos:], []byte("//")):
			if i := bytes.IndexAny(p.data[p.pos:], "\r\n"); i >= 0 {
				p.pos += i
			} else {
				p.pos = len(p.data)
			}
		case c == '/' && !p.strict && bytes.HasPrefix(p.data[p.pos:], []byte("/*")):
			i := bytes.Index(p.data[p.pos+2:], []byte("*/"))
			if i < 0 {
				return p.fail("a comment is not closed")
			}
			p.pos += i + 4
		default:
			return nil
		}
	}
	return nil
}

func (p *jsonParser) value() (*jsonValue, error) {
	if p.pos >= len(p.data) {
		return nil, p.fail("the file ends too early")
	}
	v := &jsonValue{start: p.pos}
	var err error
	switch c := p.data[p.pos]; c {
	case '{', '[':
		v.kind = c
		if p.depth++; p.depth > 500 {
			return nil, p.fail("nested too deeply")
		}
		err = p.container(v)
		p.depth--
	case '"':
		v.kind = c
		v.str, err = p.string()
	default:
		for p.pos < len(p.data) && !strings.ContainsRune(" \t\r\n,]}/", rune(p.data[p.pos])) {
			p.pos++
		}
		if !json.Valid(p.data[v.start:p.pos]) {
			return nil, errAt(p.data, v.start, "not a valid value")
		}
	}
	v.end = p.pos
	return v, err
}

func (p *jsonParser) string() (string, error) {
	start := p.pos
	for p.pos++; p.pos < len(p.data); p.pos++ {
		switch c := p.data[p.pos]; {
		case c == '\\':
			p.pos++
		case c == '"':
			p.pos++
			var s string
			if json.Unmarshal(p.data[start:p.pos], &s) != nil {
				return "", errAt(p.data, start, "not a valid string")
			}
			return s, nil
		case c < ' ':
			return "", p.fail("a string is not closed")
		}
	}
	return "", errAt(p.data, start, "a string is not closed")
}

func (p *jsonParser) container(v *jsonValue) error {
	closer := byte('}')
	if v.kind == '[' {
		closer = ']'
	}
	p.pos++
	seen := map[string]bool{}
	comma := false
	for {
		if err := p.space(); err != nil {
			return err
		}
		if p.pos >= len(p.data) {
			return p.fail("the file ends too early")
		}
		if p.data[p.pos] == closer {
			if comma && p.strict {
				return p.fail("a comma before the closing bracket")
			}
			p.pos++
			return nil
		}
		if len(v.members)+len(v.items) > 0 && !comma {
			return p.fail("a comma is missing")
		}
		var m *jsonMember
		if v.kind == '{' {
			if p.data[p.pos] != '"' {
				return p.fail("a key in quotes is expected")
			}
			m = &jsonMember{keyStart: p.pos, comma: -1}
			key, err := p.string()
			if err != nil {
				return err
			}
			if seen[key] {
				return errAt(p.data, m.keyStart, "a key appears twice")
			}
			seen[key] = true
			m.key, m.keyEnd = key, p.pos
			if err := p.space(); err != nil {
				return err
			}
			if p.pos >= len(p.data) || p.data[p.pos] != ':' {
				return p.fail("a colon is expected")
			}
			p.pos++
			if err := p.space(); err != nil {
				return err
			}
		}
		child, err := p.value()
		if err != nil {
			return err
		}
		if m != nil {
			m.val = child
			v.members = append(v.members, m)
		} else {
			v.items = append(v.items, child)
		}
		if err := p.space(); err != nil {
			return err
		}
		comma = p.pos < len(p.data) && p.data[p.pos] == ','
		if comma {
			if m != nil {
				m.comma = p.pos
			}
			p.pos++
		}
	}
}

type jsonDoc struct {
	data []byte
	root *jsonValue // nil when the file holds only space and comments
	keys []string   // where the servers are
}

func parseJSON(data []byte, strict bool) (*jsonDoc, error) {
	if !utf8.Valid(data) {
		return nil, errAt(data, 0, "the file is not UTF-8 text")
	}
	p := &jsonParser{data: data, strict: strict}
	if bytes.HasPrefix(data, []byte("\ufeff")) {
		p.pos = 3
	}
	d := &jsonDoc{data: data}
	if err := p.space(); err != nil {
		return nil, err
	}
	if p.pos == len(data) {
		return d, nil
	}
	if data[p.pos] != '{' {
		return nil, p.fail("the file must hold an object")
	}
	root, err := p.value()
	if err != nil {
		return nil, err
	}
	if err := p.space(); err != nil {
		return nil, err
	}
	if p.pos != len(data) {
		return nil, p.fail("text after the closing bracket")
	}
	d.root = root
	return d, nil
}

func parseJSONDoc(data []byte, strict bool, keys []string) (document, error) {
	d, err := parseJSON(data, strict)
	if err != nil {
		return nil, err
	}
	d.keys = keys
	at := d.root
	for _, k := range keys {
		m := at.get(k)
		if m == nil {
			break
		}
		if m.val.kind != '{' {
			return nil, errAt(data, m.val.start, fmt.Sprintf("%q must hold an object", k))
		}
		at = m.val
	}
	return d, nil
}

// chain is the objects from the root down the server keys, as far as they exist.
func (d *jsonDoc) chain() []*jsonValue {
	out := []*jsonValue{d.root}
	for _, k := range d.keys {
		m := out[len(out)-1].get(k)
		if m == nil {
			break
		}
		out = append(out, m.val)
	}
	return out
}

func (d *jsonDoc) find(name string) *jsonMember {
	c := d.chain()
	if len(c) != len(d.keys)+1 {
		return nil
	}
	return c[len(c)-1].get(name)
}

func (d *jsonDoc) decode(v *jsonValue) any {
	switch v.kind {
	case '{':
		m := map[string]any{}
		for _, c := range v.members {
			m[c.key] = d.decode(c.val)
		}
		return m
	case '[':
		list := []any{}
		for _, c := range v.items {
			list = append(list, d.decode(c))
		}
		return list
	case '"':
		return v.str
	}
	switch s := string(d.data[v.start:v.end]); s {
	case "true":
		return true
	case "false":
		return false
	case "null":
		return nil
	default:
		return json.Number(s)
	}
}

func (d *jsonDoc) entry(name string) (any, bool) {
	if m := d.find(name); m != nil {
		return d.decode(m.val), true
	}
	return nil, false
}

func (d *jsonDoc) text(name string) string {
	if m := d.find(name); m != nil {
		return string(d.data[m.keyStart:m.val.end])
	}
	return ""
}

func (d *jsonDoc) others(name string) any {
	root := map[string]any{}
	if d.root != nil {
		root = d.decode(d.root).(map[string]any)
	}
	strip(root, append(slices.Clone(d.keys), name))
	return root
}

// strip deletes the value at path and any objects that leaves empty.
func strip(m map[string]any, path []string) {
	if len(path) > 1 {
		child, ok := m[path[0]].(map[string]any)
		if !ok {
			return
		}
		strip(child, path[1:])
		if len(child) > 0 {
			return
		}
	}
	delete(m, path[0])
}

// style is how the file is laid out.
type style struct {
	nl, unit, colon string
	compact         bool
}

func (d *jsonDoc) style() style {
	s := style{nl: newline(d.data), unit: "  ", colon: ": "}
	if d.root == nil || len(d.root.members) == 0 {
		return s
	}
	first := d.root.members[0]
	between := string(d.data[first.keyEnd:first.val.start])
	s.compact = !bytes.ContainsRune(d.data[d.root.start:d.root.end], '\n')
	if s.compact && between == ":" {
		s.colon = ":"
	}
	if u, ok := d.unit(d.root); ok {
		s.unit = u
	}
	return s
}

func (d *jsonDoc) unit(v *jsonValue) (string, bool) {
	for _, m := range v.members {
		if startsLine(d.data, m.keyStart) {
			outer, inner := indentOf(d.data, v.start), indentOf(d.data, m.keyStart)
			if len(inner) > len(outer) && strings.HasPrefix(inner, outer) {
				return inner[len(outer):], true
			}
		}
		if u, ok := d.unit(m.val); ok {
			return u, true
		}
	}
	return "", false
}

func jsonText(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return ""
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// render writes v as it would sit on a line indented by indent.
func (s style) render(v any, indent string) string {
	switch v := v.(type) {
	case raw:
		return string(v)
	case []string:
		parts := make([]string, len(v))
		for i, item := range v {
			parts[i] = jsonText(item)
		}
		sep := ", "
		if s.colon == ":" {
			sep = ","
		}
		return "[" + strings.Join(parts, sep) + "]"
	case map[string]string:
		var o object
		for k, item := range v {
			o = append(o, field{k, item})
		}
		slices.SortFunc(o, func(a, b field) int { return strings.Compare(a.key, b.key) })
		return s.render(o, indent)
	case object:
		if len(v) == 0 {
			return "{}"
		}
		parts := make([]string, len(v))
		inner := indent + s.unit
		for i, f := range v {
			parts[i] = s.member(f.key, f.value, inner)
		}
		if s.compact {
			return "{" + strings.Join(parts, ",") + "}"
		}
		return "{" + s.nl + inner + strings.Join(parts, ","+s.nl+inner) + s.nl + indent + "}"
	}
	return jsonText(v)
}

func (s style) member(key string, v any, indent string) string {
	return jsonText(key) + s.colon + s.render(v, indent)
}

func (d *jsonDoc) set(name string, want []field, owned []string) ([]edit, int, error) {
	s := d.style()
	if m := d.find(name); m != nil {
		value := object(slices.Clone(want))
		// Keep what the person added to the entry.
		for _, c := range m.val.members {
			i := slices.IndexFunc(value, func(f field) bool { return f.key == c.key })
			switch kept := raw(d.data[c.val.start:c.val.end]); {
			case slices.Contains(owned, c.key):
			case i >= 0:
				value[i].value = kept
			default:
				value = append(value, field{c.key, kept})
			}
		}
		s.compact = !bytes.ContainsRune(d.data[m.val.start:m.val.end], '\n') && s.compact
		return []edit{{m.val.start, m.val.end, s.render(value, indentOf(d.data, m.keyStart))}}, 0, nil
	}
	// Build the entry inside whatever parents are missing.
	c := d.chain()
	missing := d.keys[len(c)-1:]
	key, value := name, any(object(want))
	for i := len(missing) - 1; i >= 0; i-- {
		key, value = missing[i], object{{key, value}}
	}
	if d.root == nil {
		text := s.render(object{{key, value}}, "") + s.nl
		if len(bytes.TrimPrefix(d.data, []byte("\ufeff"))) > 0 && !bytes.HasSuffix(d.data, []byte("\n")) {
			text = s.nl + text
		}
		return []edit{{len(d.data), len(d.data), text}}, len(missing), nil
	}
	return d.insert(c[len(c)-1], key, value, s), len(missing), nil
}

// insert adds a member at the end of an object.
func (d *jsonDoc) insert(obj *jsonValue, key string, value any, s style) []edit {
	open, closer := obj.start+1, obj.end-1
	outer := indentOf(d.data, obj.start)
	if len(obj.members) == 0 {
		inner := outer + s.unit
		if s.compact {
			return []edit{{closer, closer, s.member(key, value, inner)}}
		}
		text := s.member(key, value, inner)
		if len(bytes.TrimSpace(d.data[open:closer])) == 0 {
			return []edit{{open, closer, s.nl + inner + text + s.nl + outer}}
		}
		if startsLine(d.data, closer) {
			i := lineStart(d.data, closer)
			return []edit{{i, i, inner + text + s.nl}}
		}
		return []edit{{closer, closer, s.nl + inner + text + s.nl + outer}}
	}
	last := obj.members[len(obj.members)-1]
	inner := outer + s.unit
	multiline := false
	for _, m := range obj.members {
		if startsLine(d.data, m.keyStart) {
			inner, multiline = indentOf(d.data, m.keyStart), true
		}
	}
	multiline = multiline || !s.compact && bytes.ContainsRune(d.data[obj.start:obj.end], '\n')
	after := last.val.end
	if last.comma >= 0 {
		after = last.comma + 1
	}
	if !multiline {
		s.compact = true
		text := s.member(key, value, inner)
		if last.comma >= 0 {
			return []edit{{after, after, text + ","}}
		}
		if s.colon != ":" {
			text = " " + text
		}
		return []edit{{after, after, "," + text}}
	}
	s.compact = false
	text := s.nl + inner + s.member(key, value, inner)
	// Go past a comment that ends the last member's line.
	p := &jsonParser{data: d.data, pos: after}
	for p.pos < closer {
		c := d.data[p.pos]
		if c == ' ' || c == '\t' {
			p.pos++
		} else if bytes.HasPrefix(d.data[p.pos:], []byte("//")) {
			for p.pos < closer && d.data[p.pos] != '\n' && d.data[p.pos] != '\r' {
				p.pos++
			}
		} else if bytes.HasPrefix(d.data[p.pos:], []byte("/*")) {
			p.pos += bytes.Index(d.data[p.pos+2:], []byte("*/")) + 4
		} else {
			break
		}
	}
	end := p.pos
	if d.data[end] != '\n' && d.data[end] != '\r' {
		end = after // more of the object on the same line
	}
	if last.comma >= 0 {
		return []edit{{end, end, text + ","}}
	}
	if end == last.val.end {
		return []edit{{end, end, "," + text}}
	}
	return []edit{{last.val.end, last.val.end, ","}, {end, end, text}}
}

func (d *jsonDoc) remove(name string, parents int) []edit {
	if d.find(name) == nil {
		return nil
	}
	c := d.chain()
	path := append(slices.Clone(d.keys), name)
	if parents < 0 || parents > len(d.keys) {
		parents = len(d.keys)
	}
	// Climb while the object would be left with nothing in it.
	level := len(c) - 1
	for parents > 0 && level > 0 && d.alone(c[level], path[level]) {
		level--
		parents--
	}
	obj, key := c[level], path[level]
	i := slices.IndexFunc(obj.members, func(m *jsonMember) bool { return m.key == key })
	m := obj.members[i]
	switch {
	case m.comma >= 0:
		start, end := m.keyStart, m.comma+1
		for end < len(d.data) && (d.data[end] == ' ' || d.data[end] == '\t' || d.data[end] == '\r') {
			end++
		}
		if startsLine(d.data, start) && end < len(d.data) && d.data[end] == '\n' {
			return []edit{{lineStart(d.data, start), end + 1, ""}}
		}
		return []edit{{start, end, ""}}
	case i > 0:
		comma := obj.members[i-1].comma
		start := d.spaceBefore(m, comma+1)
		if start == comma+1 {
			return []edit{{comma, m.val.end, ""}}
		}
		return []edit{{comma, comma + 1, ""}, {start, m.val.end, ""}}
	case d.alone(obj, key):
		return []edit{{obj.start + 1, obj.end - 1, ""}}
	}
	return []edit{{d.spaceBefore(m, obj.start+1), m.val.end, ""}}
}

// spaceBefore is where the white space before a member starts, not going back
// past limit. It keeps the newline when more follows the member on its line,
// which would otherwise join a comment on the line above.
func (d *jsonDoc) spaceBefore(m *jsonMember, limit int) int {
	rest := bytes.TrimLeft(d.data[m.val.end:], " \t\r")
	floor := limit
	if len(rest) > 0 && rest[0] != '\n' {
		floor = max(limit, lineStart(d.data, m.keyStart))
	}
	start := m.keyStart
	for start > floor && strings.IndexByte(" \t\r\n", d.data[start-1]) >= 0 {
		start--
	}
	return start
}

// alone reports whether key is all an object holds, comments included.
func (d *jsonDoc) alone(obj *jsonValue, key string) bool {
	if len(obj.members) != 1 || obj.members[0].key != key {
		return false
	}
	m := obj.members[0]
	end := m.val.end
	if m.comma >= 0 {
		end = m.comma + 1
	}
	return len(bytes.TrimSpace(d.data[obj.start+1:m.keyStart])) == 0 && len(bytes.TrimSpace(d.data[end:obj.end-1])) == 0
}
