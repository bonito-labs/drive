package merge

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"go.yaml.in/yaml/v3"
)

type shape byte

const (
	scalar shape = iota
	mapping
	list
)

// node is a value of JSON, YAML or TOML.
type node struct {
	kind      shape
	value     string   // of a scalar, written in one fixed way
	keys      []string // of a mapping
	kids      []*node
	line, end int    // the first and last line, if the parser says so
	sum       uint64 // equal for equal values
}

const maxDepth = 200

func leaf(value string, at int) *node {
	return &node{value: value, line: at, end: at, sum: hash(1, value)}
}

// finish computes the sum of a node with kids. The order of a mapping does not count.
func (n *node) finish() *node {
	n.sum = uint64(n.kind) + 1
	for i, kid := range n.kids {
		if n.kind == mapping {
			n.sum += hash(kid.sum, n.keys[i])
		} else {
			n.sum = hash(n.sum^kid.sum, "")
		}
	}
	return n
}

// sameNode reports whether two values are equal and in the same order.
func sameNode(a, b *node) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.sum == b.sum && slices.Equal(a.keys, b.keys) && slices.EqualFunc(a.kids, b.kids, sameNode)
}

func (n *node) kid(key string) *node {
	if i := slices.Index(n.keys, key); i >= 0 {
		return n.kids[i]
	}
	return nil
}

// text writes all values below a node.
func (n *node) text() string {
	if n.kind == scalar {
		return plain(n.value)
	}
	var all []string
	for _, kid := range n.kids {
		all = append(all, kid.text())
	}
	return strings.Join(all, " ")
}

func (n *node) byKey() map[string]*node {
	all := make(map[string]*node, len(n.keys))
	for i, key := range n.keys {
		all[key] = n.kids[i]
	}
	return all
}

// fields are the scalar members of a mapping.
func (n *node) fields() map[string]string {
	all := map[string]string{}
	for i, key := range n.keys {
		if n.kids[i].kind == scalar {
			all[key] = n.kids[i].value
		}
	}
	return all
}

func (j *job) parse(text string) (*node, bool) {
	j.spend(j.kind.cost * len(text))
	if j.kind.format == "toml" {
		j.spendTOML(text)
	}
	return j.kind.parse(text)
}

func (j *job) tree(s side) (*node, bool) {
	if j.trees[s] == nil {
		text := strings.Join(j.all[s], "\n") + "\n"
		n, ok := j.parse(text)
		if !ok {
			return nil, false
		}
		j.trees[s] = n
	}
	return j.trees[s], true
}

func like(n *node) string {
	if n.kind != scalar {
		return string(rune('0' + n.kind))
	}
	switch {
	case strings.HasPrefix(n.value, `"`), strings.HasPrefix(n.value, "!!str"):
		return "text"
	case strings.Contains(n.value, "true"), strings.Contains(n.value, "false"):
		return "switch"
	}
	return "number"
}

// parseJSON reads one JSON value. Objects that name a member twice are refused.
func parseJSON(text string) (*node, bool) {
	if !json.Valid([]byte(text)) {
		return nil, false
	}
	p := &jsonParser{text: text}
	return p.value(0)
}

// jsonParser reads text that is known to be valid.
type jsonParser struct {
	text     string
	at, line int
}

func (p *jsonParser) space() {
	for ; p.at < len(p.text) && strings.IndexByte(" \t\r\n", p.text[p.at]) >= 0; p.at++ {
		if p.text[p.at] == '\n' {
			p.line++
		}
	}
}

func (p *jsonParser) value(depth int) (*node, bool) {
	p.space()
	switch p.text[p.at] {
	case '{', '[':
		return p.container(depth)
	case '"':
		return leaf(p.quoted(), p.line), true
	}
	start := p.at
	for p.at < len(p.text) && strings.IndexByte(",]} \t\r\n", p.text[p.at]) < 0 {
		p.at++
	}
	return leaf(p.text[start:p.at], p.line), true
}

// quoted reads a string and returns it written in one fixed way.
func (p *jsonParser) quoted() string {
	start, plain := p.at, true
	replacements := 0
	for p.at++; p.text[p.at] != '"'; p.at++ {
		if p.text[p.at] == '\\' {
			p.at++
			plain = false
			if p.text[p.at] == 'u' && strings.EqualFold(p.text[p.at+1:p.at+5], "fffd") {
				replacements++
			}
		} else if p.text[p.at] >= 0x7f {
			plain = false
		}
	}
	p.at++
	raw := p.text[start:p.at]
	var said string
	if plain || json.Unmarshal([]byte(raw), &said) != nil {
		return raw
	}
	// Unmarshal replaces lone surrogates with U+FFFD. Keep the original
	// code units distinct while normalizing equivalent escape spellings.
	if strings.Count(said, "\uFFFD") != replacements+strings.Count(raw, "\uFFFD") {
		return quoteSurrogates(raw)
	}
	return strconv.Quote(said)
}

// quoteSurrogates normalizes the text between unpaired UTF-16 escapes.
// A literal backslash is doubled by strconv.Quote, so it stays distinct.
func quoteSurrogates(raw string) string {
	var out strings.Builder
	out.WriteByte('"')
	start := 1
	write := func(end int) {
		var text string
		_ = json.Unmarshal([]byte("\""+raw[start:end]+"\""), &text)
		q := strconv.Quote(text)
		out.WriteString(q[1 : len(q)-1])
	}
	for i := 1; i < len(raw)-1; i++ {
		if raw[i] != '\\' {
			continue
		}
		if raw[i+1] != 'u' {
			i++
			continue
		}
		code, _ := strconv.ParseUint(raw[i+2:i+6], 16, 16)
		if code < 0xd800 || code > 0xdfff {
			i += 5
			continue
		}
		if code < 0xdc00 && i+12 < len(raw) && raw[i+6:i+8] == "\\u" {
			next, _ := strconv.ParseUint(raw[i+8:i+12], 16, 16)
			if next >= 0xdc00 && next <= 0xdfff {
				i += 11
				continue
			}
		}
		write(i)
		out.WriteString(strings.ToLower(raw[i : i+6]))
		start = i + 6
		i += 5
	}
	write(len(raw) - 1)
	out.WriteByte('"')
	return out.String()
}

func (p *jsonParser) container(depth int) (*node, bool) {
	n := &node{kind: mapping, line: p.line}
	last := byte('}')
	if p.text[p.at] == '[' {
		n.kind, last = list, ']'
	}
	if depth > maxDepth {
		return nil, false
	}
	p.at++
	seen := map[string]bool{}
	for {
		p.space()
		if p.text[p.at] == last {
			p.at++
			n.end = p.line
			return n.finish(), true
		}
		if p.text[p.at] == ',' {
			p.at++
			continue
		}
		if n.kind == mapping {
			key := p.quoted()
			if seen[key] {
				return nil, false
			}
			seen[key] = true
			n.keys = append(n.keys, key)
			p.space()
			p.at++
		}
		kid, ok := p.value(depth + 1)
		if !ok {
			return nil, false
		}
		n.kids = append(n.kids, kid)
	}
}

// parseYAML reads every document of a file. The root holds them by number.
func parseYAML(text string) (*node, bool) {
	decoder := yaml.NewDecoder(strings.NewReader(text))
	root := &node{kind: mapping, end: strings.Count(text, "\n")}
	for {
		var doc yaml.Node
		if err := decoder.Decode(&doc); errors.Is(err, io.EOF) {
			return root.finish(), true
		} else if err != nil || len(doc.Content) != 1 {
			return nil, false
		}
		n, ok := fromYAML(doc.Content[0], root.end, 0)
		if !ok {
			return nil, false
		}
		root.keys, root.kids = append(root.keys, "document "+strconv.Itoa(len(root.kids)+1)), append(root.kids, n)
	}
}

func fromYAML(y *yaml.Node, end, depth int) (*node, bool) {
	n := &node{line: y.Line - 1, end: end}
	if depth > maxDepth {
		return nil, false
	}
	step := 1
	switch y.Kind {
	case yaml.MappingNode:
		n.kind, step = mapping, 2
	case yaml.SequenceNode:
		n.kind = list
	case yaml.AliasNode:
		return leaf("*"+y.Value, y.Line-1), true
	default:
		return leaf(y.ShortTag()+" "+y.Value+" &"+y.Anchor, y.Line-1), true
	}
	seen := map[string]bool{}
	for i := 0; i < len(y.Content); i += step {
		last := end
		if i+step < len(y.Content) {
			last = max(y.Content[i+step].Line-2, y.Content[i].Line-1)
		}
		if n.kind == mapping {
			key := y.Content[i]
			if key.Kind != yaml.ScalarNode || seen[key.Value] {
				return nil, false
			}
			seen[key.Value] = true
			n.keys = append(n.keys, key.Value)
		}
		kid, ok := fromYAML(y.Content[i+step-1], last, depth+1)
		if !ok {
			return nil, false
		}
		n.kids = append(n.kids, kid)
	}
	if y.Anchor != "" || y.Style&yaml.TaggedStyle != 0 {
		n.keys, n.kids = append(n.keys, "&"), append(n.kids, leaf(y.Anchor+" "+y.Tag, n.line))
		if n.kind == list {
			n.keys = nil
		}
	}
	return n.finish(), true
}

// spendTOML counts what the parser does with names: it writes the full name of
// every key several times, and once more for every dot in it.
func (j *job) spendTOML(text string) {
	type table struct{ size, dots int }
	open := []table{{}} // the name so far, for every bracket that is open
	start, named := 0, false
	name := func(end int) table {
		key := text[start:end]
		above := open[len(open)-1]
		t := table{above.size + 25 + len(key), above.dots + 1 + strings.Count(key, ".")}
		j.spend(2 * t.dots * (t.size + 25*t.dots))
		return t
	}
	key := table{}
	for i := 0; i < len(text); i++ {
		switch c := text[i]; c {
		case '"', '\'':
			end := text[i : i+1]
			if long := strings.Repeat(end, 3); strings.HasPrefix(text[i:], long) {
				end = long
			}
			for i += len(end); i < len(text) && !strings.HasPrefix(text[i:], end) && (len(end) == 3 || text[i] != '\n'); i++ {
				if c == '"' && text[i] == '\\' {
					i++
				}
			}
			i += len(end) - 1
			for len(end) == 3 && i+1 < len(text) && text[i+1] == c {
				i++
			}
		case '#':
			for i+1 < len(text) && text[i+1] != '\n' {
				i++
			}
		case '=':
			key, named = name(i), true
			start = i + 1
		case '[', '{':
			if len(open) == 1 && !named { // the title of a table
				end := i
				for end < len(text) && text[end] != '\n' {
					end++
				}
				open[0] = table{}
				start = i
				open[0] = name(end)
				i = end - 1
				continue
			}
			j.spend(100 * len(open))
			open, start, named = append(open, key), i+1, false
		case ']', '}':
			if len(open) > 1 {
				open = open[:len(open)-1]
			}
		case ',', '\n':
			if start = i + 1; len(open) == 1 {
				named = false
			}
		}
	}
}

func parseTOML(text string) (*node, bool) {
	all := map[string]any{}
	if _, err := toml.Decode(text, &all); err != nil {
		return nil, false
	}
	return fromTOML(all, 0)
}

func fromTOML(value any, depth int) (*node, bool) {
	n := &node{}
	add := func(kid any) bool {
		k, ok := fromTOML(kid, depth+1)
		n.kids = append(n.kids, k)
		return ok
	}
	if depth > maxDepth {
		return nil, false
	}
	switch value := value.(type) {
	case map[string]any:
		n.kind = mapping
		for _, key := range slices.Sorted(maps.Keys(value)) {
			if n.keys = append(n.keys, key); !add(value[key]) {
				return nil, false
			}
		}
	case []map[string]any:
		n.kind = list
		for _, kid := range value {
			if !add(kid) {
				return nil, false
			}
		}
	case []any:
		n.kind = list
		for _, kid := range value {
			if !add(kid) {
				return nil, false
			}
		}
	case string:
		return leaf(strconv.Quote(value), 0), true
	default:
		return leaf(fmt.Sprint(value), 0), true
	}
	return n.finish(), true
}

func validXML(text string) bool {
	d := xml.NewDecoder(strings.NewReader(text))
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	for {
		if _, err := d.Token(); errors.Is(err, io.EOF) {
			return true
		} else if err != nil {
			return false
		}
	}
}
