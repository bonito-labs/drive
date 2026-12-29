package connect

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

type tomlValue struct {
	start, end int
	kind       byte // " string, { inline table, [ array, 0 anything else
	str        string
	items      []*tomlValue
	pairs      []tomlPair
}

type tomlPair struct {
	keys []string
	val  *tomlValue
}

// tomlStmt is one table header or one key and value.
type tomlStmt struct {
	header     bool
	path       []string // full path; tables of an array carry "#n"
	start, end int      // whole lines, newline included
	val        *tomlValue
}

type tomlParser struct {
	data  []byte
	pos   int
	depth int
	// kinds says how each path was defined: h header, i implied by a header,
	// d dotted key, v value, a array of tables.
	kinds map[string]byte
	count map[string]int
	stmts []tomlStmt
}

func (p *tomlParser) fail(what string) error { return errAt(p.data, p.pos, what) }

func (p *tomlParser) has(s string) bool { return bytes.HasPrefix(p.data[p.pos:], []byte(s)) }

func (p *tomlParser) blank() {
	for p.pos < len(p.data) && (p.data[p.pos] == ' ' || p.data[p.pos] == '\t') {
		p.pos++
	}
}

func (p *tomlParser) comment() {
	if p.has("#") {
		for p.pos < len(p.data) && p.data[p.pos] != '\n' && !p.has("\r\n") {
			p.pos++
		}
	}
}

// space skips white space, newlines and comments.
func (p *tomlParser) space() {
	for {
		p.blank()
		p.comment()
		switch {
		case p.has("\n"):
			p.pos++
		case p.has("\r\n"):
			p.pos += 2
		default:
			return
		}
	}
}

func (p *tomlParser) eol() error {
	p.blank()
	p.comment()
	switch {
	case p.pos == len(p.data):
	case p.has("\n"):
		p.pos++
	case p.has("\r\n"):
		p.pos += 2
	default:
		return p.fail("text after the value")
	}
	return nil
}

var bareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+`)

func (p *tomlParser) keys() ([]string, error) {
	var out []string
	for {
		p.blank()
		var key string
		switch {
		case p.has(`"""`) || p.has(`'''`):
			return nil, p.fail("a key cannot span lines")
		case p.has(`"`) || p.has(`'`):
			s, err := p.string()
			if err != nil {
				return nil, err
			}
			key = s
		default:
			m := bareKey.Find(p.data[p.pos:])
			if m == nil {
				return nil, p.fail("a key is expected")
			}
			p.pos += len(m)
			key = string(m)
		}
		if strings.ContainsAny(key, "\x00"+inArray) {
			return nil, p.fail("a key has a control character")
		}
		out = append(out, key)
		p.blank()
		if !p.has(".") {
			return out, nil
		}
		p.pos++
	}
}

func (p *tomlParser) string() (string, error) {
	start := p.pos
	q := p.data[p.pos]
	quote := strings.Repeat(string(q), 3)
	multi := p.has(quote)
	if multi {
		p.pos += 3
		if p.has("\r\n") {
			p.pos += 2
		} else if p.has("\n") {
			p.pos++
		}
	} else {
		p.pos++
	}
	var out strings.Builder
	for p.pos < len(p.data) {
		c := p.data[p.pos]
		switch {
		case multi && p.has(quote):
			n := 0
			for p.pos+n < len(p.data) && p.data[p.pos+n] == q {
				n++
			}
			if n > 5 {
				return "", p.fail("too many quotes")
			}
			out.WriteString(quote[:n-3])
			p.pos += n
			return out.String(), nil
		case !multi && c == q:
			p.pos++
			return out.String(), nil
		case c == '\\' && q == '"':
			if err := p.escape(&out, multi); err != nil {
				return "", err
			}
			continue
		case c < ' ' && c != '\t' && !(multi && (c == '\n' || p.has("\r\n"))):
			return "", errAt(p.data, start, "a string is not closed")
		}
		out.WriteByte(c)
		p.pos++
	}
	return "", errAt(p.data, start, "a string is not closed")
}

func (p *tomlParser) escape(out *strings.Builder, multi bool) error {
	p.pos++
	if p.pos >= len(p.data) {
		return p.fail("a string is not closed")
	}
	c := p.data[p.pos]
	if i := strings.IndexByte(`btnfr"\e`, c); i >= 0 {
		out.WriteByte("\b\t\n\f\r\"\\\x1b"[i])
		p.pos++
		return nil
	}
	if n := map[byte]int{'x': 2, 'u': 4, 'U': 8}[c]; n > 0 && p.pos+n < len(p.data) {
		r, err := strconv.ParseUint(string(p.data[p.pos+1:p.pos+1+n]), 16, 32)
		if err != nil || !utf8.ValidRune(rune(r)) {
			return p.fail("not a valid escape")
		}
		out.WriteRune(rune(r))
		p.pos += n + 1
		return nil
	}
	if rest := bytes.TrimLeft(p.data[p.pos:], " \t\r"); multi && len(rest) > 0 && rest[0] == '\n' {
		for p.pos < len(p.data) && strings.IndexByte(" \t\r\n", p.data[p.pos]) >= 0 {
			p.pos++
		}
		return nil
	}
	return p.fail("not a valid escape")
}

var scalar = regexp.MustCompile(`^(true|false|[+-]?(inf|nan)|0x[0-9A-Fa-f](_?[0-9A-Fa-f])*|0o[0-7](_?[0-7])*|0b[01](_?[01])*|` +
	`[+-]?(0|[1-9](_?\d)*)(\.\d(_?\d)*)?([eE][+-]?\d(_?\d)*)?|` +
	`\d{4}-\d\d-\d\d([Tt ]\d\d:\d\d(:\d\d(\.\d+)?)?([Zz]|[+-]\d\d:\d\d)?)?|\d\d:\d\d(:\d\d(\.\d+)?)?)$`)

var date = regexp.MustCompile(`^\d{4}-\d\d-\d\d$`)

func (p *tomlParser) value() (*tomlValue, error) {
	v := &tomlValue{start: p.pos}
	if p.depth++; p.depth > 500 {
		return nil, p.fail("nested too deeply")
	}
	defer func() { p.depth-- }()
	var err error
	switch {
	case p.has(`"`) || p.has(`'`):
		v.kind = '"'
		v.str, err = p.string()
	case p.has("["):
		v.kind = '['
		p.pos++
		for {
			p.space()
			if p.has("]") {
				break
			}
			item, err := p.value()
			if err != nil {
				return nil, err
			}
			v.items = append(v.items, item)
			p.space()
			if p.has(",") {
				p.pos++
			} else if !p.has("]") {
				return nil, p.fail("a comma or ] is expected")
			}
		}
		p.pos++
	case p.has("{"):
		v.kind = '{'
		p.pos++
		seen := map[string]byte{}
		for {
			p.space()
			if p.has("}") {
				break
			}
			keys, err := p.keys()
			if err != nil {
				return nil, err
			}
			if !p.has("=") {
				return nil, p.fail("= is expected")
			}
			p.pos++
			p.blank()
			item, err := p.value()
			if err != nil {
				return nil, err
			}
			for i := range keys {
				k, kind := strings.Join(keys[:i+1], "\x00"), byte('d')
				if i == len(keys)-1 {
					kind = 'v'
				}
				if old := seen[k]; old != 0 && (old != 'd' || kind != 'd') {
					return nil, p.fail("a key appears twice")
				}
				seen[k] = kind
			}
			v.pairs = append(v.pairs, tomlPair{keys, item})
			p.space()
			if p.has(",") {
				p.pos++
			} else if !p.has("}") {
				return nil, p.fail("a comma or } is expected")
			}
		}
		p.pos++
	default:
		word := func() {
			for p.pos < len(p.data) && strings.IndexByte(" \t\r\n,]}#", p.data[p.pos]) < 0 {
				p.pos++
			}
		}
		word()
		// A date and a time may be split by one space.
		if date.Match(p.data[v.start:p.pos]) && p.pos+2 < len(p.data) && p.data[p.pos] == ' ' && p.data[p.pos+1] >= '0' && p.data[p.pos+1] <= '9' {
			p.pos++
			word()
		}
		if !scalar.Match(p.data[v.start:p.pos]) {
			return nil, errAt(p.data, v.start, "not a valid value")
		}
	}
	v.end = p.pos
	return v, err
}

// inArray starts the path element that numbers a table of an array. Keys
// cannot hold it, nor the separator of key.
const inArray = "\x01"

func key(path []string) string { return strings.Join(path, "\x00") }

// descend adds names to base, stepping into the latest table of an array.
func (p *tomlParser) descend(base []string, names []string, last bool) ([]string, error) {
	path := append([]string{}, base...)
	for i, n := range names {
		path = append(path, n)
		k := key(path)
		if i == len(names)-1 && !last {
			break
		}
		switch p.kinds[k] {
		case 'v':
			return nil, p.fail("a key appears twice")
		case 'a':
			path = append(path, inArray+strconv.Itoa(p.count[k]))
		}
	}
	return path, nil
}

func parseTOML(data []byte) (*tomlParser, error) {
	if !utf8.Valid(data) {
		return nil, errAt(data, 0, "the file is not UTF-8 text")
	}
	p := &tomlParser{data: data, kinds: map[string]byte{}, count: map[string]int{}}
	if bytes.HasPrefix(data, []byte("\ufeff")) {
		p.pos = 3
	}
	var table []string
	for {
		start := p.pos // a line start, or just past the byte order mark
		p.blank()
		if p.pos == len(data) {
			return p, nil
		}
		if p.has("#") || p.has("\n") || p.has("\r\n") {
			if err := p.eol(); err != nil {
				return nil, err
			}
			continue
		}
		if p.has("[") {
			array := p.has("[[")
			closer := "]"
			if array {
				closer = "]]"
			}
			p.pos += len(closer)
			names, err := p.keys()
			if err != nil {
				return nil, err
			}
			if !p.has(closer) {
				return nil, p.fail("] is expected")
			}
			p.pos += len(closer)
			path, err := p.descend(nil, names, false)
			if err != nil {
				return nil, err
			}
			for i := 1; i < len(path); i++ {
				if k := key(path[:i]); p.kinds[k] == 0 {
					p.kinds[k] = 'i'
				}
			}
			k := key(path)
			switch {
			case array && (p.kinds[k] == 0 || p.kinds[k] == 'a'):
				p.kinds[k] = 'a'
				p.count[k]++
				path = append(path, inArray+strconv.Itoa(p.count[k]))
			case !array && (p.kinds[k] == 0 || p.kinds[k] == 'i'):
				p.kinds[k] = 'h'
			default:
				return nil, p.fail("a table appears twice")
			}
			if err := p.eol(); err != nil {
				return nil, err
			}
			table = path
			p.stmts = append(p.stmts, tomlStmt{header: true, path: path, start: start, end: p.pos})
			continue
		}
		names, err := p.keys()
		if err != nil {
			return nil, err
		}
		if !p.has("=") {
			return nil, p.fail("= is expected")
		}
		p.pos++
		p.blank()
		path := append([]string{}, table...)
		for i, n := range names {
			path = append(path, n)
			k := key(path)
			if old := p.kinds[k]; i < len(names)-1 {
				if old == 'v' || old == 'a' || old == 'h' {
					return nil, p.fail("a key appears twice")
				}
				p.kinds[k] = 'd'
			} else if old != 0 {
				return nil, p.fail("a key appears twice")
			} else {
				p.kinds[k] = 'v'
			}
		}
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		if err := p.eol(); err != nil {
			return nil, err
		}
		p.stmts = append(p.stmts, tomlStmt{path: path, start: start, end: p.pos, val: v})
	}
}
