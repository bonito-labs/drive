package doctext

// The objects of a PDF. They are found by scanning the file and not through
// its cross-reference table, so that a damaged table costs nothing.

import (
	"bytes"
	"cmp"
	"compress/zlib"
	"encoding/ascii85"
	"io"
	"slices"
	"strconv"
)

const (
	maxObjects = 1 << 20
	maxNesting = 64
)

type (
	name string // /Name
	op   string // a bare word: an operator, true, false or null
	ref  int
	dict map[name]any
)

type stream struct {
	dict dict
	data []byte // as it is in the file
}

type lexer struct {
	data  []byte
	at    int
	depth int
}

func isSpace(c byte) bool { return c == ' ' || c >= '\t' && c <= '\r' || c == 0 }

func isDelimiter(c byte) bool { return bytes.IndexByte([]byte("()<>[]{}/%"), c) >= 0 }

func (l *lexer) space() {
	for l.at < len(l.data) {
		switch c := l.data[l.at]; {
		case isSpace(c):
			l.at++
		case c == '%':
			for l.at < len(l.data) && l.data[l.at] != '\n' && l.data[l.at] != '\r' {
				l.at++
			}
		default:
			return
		}
	}
}

func (l *lexer) word() []byte {
	from := l.at
	for l.at < len(l.data) && !isSpace(l.data[l.at]) && !isDelimiter(l.data[l.at]) {
		l.at++
	}
	return l.data[from:l.at]
}

// next reads one value. It reports false at the end. A closing bracket comes
// back as an op.
func (l *lexer) next() (any, bool) {
	l.space()
	if l.at >= len(l.data) {
		return nil, false
	}
	switch c := l.data[l.at]; c {
	case '/':
		l.at++
		return name(unescapeName(l.word())), true
	case '(':
		return l.literal(), true
	case '<':
		if l.at+1 < len(l.data) && l.data[l.at+1] == '<' {
			l.at += 2
			d := dict{}
			for _, v := range pairs(l.until(">>")) {
				if key, ok := v[0].(name); ok {
					d[key] = v[1]
				}
			}
			return d, true
		}
		return l.hex(), true
	case '>':
		if l.at+1 < len(l.data) && l.data[l.at+1] == '>' {
			l.at += 2
			return op(">>"), true
		}
		l.at++
		return op(">"), true
	case '[':
		l.at++
		return l.until("]"), true
	case ']', ')', '{', '}':
		l.at++
		return op(l.data[l.at-1 : l.at]), true
	}
	w := l.word()
	if c := w[0]; c == '+' || c == '-' || c == '.' || c >= '0' && c <= '9' {
		if n, err := strconv.ParseFloat(string(w), 64); err == nil {
			return n, true
		}
	}
	return op(w), true
}

func pairs(list []any) [][2]any {
	out := make([][2]any, 0, len(list)/2)
	for i := 0; i+1 < len(list); i += 2 {
		out = append(out, [2]any{list[i], list[i+1]})
	}
	return out
}

// until reads values up to a closing bracket, joining "1 0 R" to a reference.
func (l *lexer) until(end op) []any {
	if l.depth++; l.depth > maxNesting {
		panic("doctext: too deep")
	}
	defer func() { l.depth-- }()
	var list []any
	for {
		v, ok := l.next()
		switch {
		case !ok || v == end:
			return list
		case v == op("R") && len(list) >= 2:
			if n, ok := list[len(list)-2].(float64); ok {
				list = append(list[:len(list)-2], ref(n))
				continue
			}
		}
		if len(list) >= maxObjects {
			panic("doctext: too many values")
		}
		list = append(list, v)
	}
}

func unescapeName(w []byte) []byte {
	if bytes.IndexByte(w, '#') < 0 {
		return w
	}
	var out []byte
	for i := 0; i < len(w); i++ {
		if w[i] == '#' && i+2 < len(w) {
			if n, err := strconv.ParseUint(string(w[i+1:i+3]), 16, 8); err == nil {
				out, i = append(out, byte(n)), i+2
				continue
			}
		}
		out = append(out, w[i])
	}
	return out
}

func (l *lexer) literal() []byte {
	var out []byte
	open := 0
	for l.at++; l.at < len(l.data); l.at++ {
		c := l.data[l.at]
		switch c {
		case '(':
			open++
		case ')':
			if open == 0 {
				l.at++
				return out
			}
			open--
		case '\\':
			if l.at++; l.at >= len(l.data) {
				return out
			}
			switch c = l.data[l.at]; c {
			case 'n':
				c = '\n'
			case 'r':
				c = '\r'
			case 't':
				c = '\t'
			case 'b':
				c = '\b'
			case 'f':
				c = '\f'
			case '\r', '\n':
				if c == '\r' && l.at+1 < len(l.data) && l.data[l.at+1] == '\n' {
					l.at++
				}
				continue
			default:
				if c >= '0' && c <= '7' {
					n := int(c - '0')
					for k := 0; k < 2 && l.at+1 < len(l.data) && l.data[l.at+1] >= '0' && l.data[l.at+1] <= '7'; k++ {
						l.at++
						n = n*8 + int(l.data[l.at]-'0')
					}
					c = byte(n)
				}
			}
		}
		out = append(out, c)
	}
	return out
}

func (l *lexer) hex() []byte {
	var out []byte
	high, half := byte(0), false
	for l.at++; l.at < len(l.data); l.at++ {
		c := l.data[l.at]
		var v byte
		switch {
		case c == '>':
			l.at++
			if half {
				out = append(out, high<<4)
			}
			return out
		case c >= '0' && c <= '9':
			v = c - '0'
		case c|0x20 >= 'a' && c|0x20 <= 'f':
			v = c | 0x20 - 'a' + 10
		default:
			continue
		}
		if half {
			out = append(out, high<<4|v)
		}
		high, half = v, !half
	}
	return out
}

type pdfFile struct {
	*writer
	objects map[ref]any
	trailer []dict
}

// charge counts work against the limit on what is unpacked.
func (p *pdfFile) charge(n int) {
	if p.unpacked += n; p.unpacked >= maxUnpack {
		panic(errFull)
	}
}

// header reports the number of the object whose "obj" keyword is at i.
func header(data []byte, i int) (ref, bool) {
	back := func(accept func(byte) bool) int {
		from := i
		for i > 0 && accept(data[i-1]) {
			i--
		}
		return from - i
	}
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	if back(isSpace) == 0 || back(digit) == 0 || back(isSpace) == 0 {
		return 0, false
	}
	end := i
	n := back(digit)
	if n == 0 || n > 9 {
		return 0, false
	}
	number, _ := strconv.Atoi(string(data[i:end]))
	return ref(number), true
}

func (p *pdfFile) load(data []byte) {
	type found struct {
		at int
		s  stream
	}
	var packed []found
	latest := map[ref]int{} // where each object was defined
	for at := 0; ; {
		p.step()
		i := bytes.Index(data[at:], []byte("obj"))
		if i < 0 {
			break
		}
		i += at
		at = i + 3
		number, ok := header(data, i)
		if !ok || len(p.objects) >= maxObjects {
			continue
		}
		l := &lexer{data: data, at: i + 3}
		value, ok := l.next()
		if !ok {
			continue
		}
		at = l.at
		if d, ok := value.(dict); ok {
			l.space()
			if bytes.HasPrefix(data[l.at:], []byte("stream")) {
				s := stream{dict: d}
				s.data, at = body(data, l.at+6, d)
				value = s
				switch d["Type"] {
				case name("ObjStm"):
					packed = append(packed, found{i, s})
				case name("XRef"):
					p.trailer = append(p.trailer, d)
				}
			}
		}
		p.objects[number], latest[number] = value, i
	}
	for at := 0; len(p.trailer) < 1000; {
		i := bytes.Index(data[at:], []byte("trailer"))
		if i < 0 {
			break
		}
		at += i + 7
		l := &lexer{data: data, at: at}
		v, ok := l.next()
		at = l.at // never read the same bytes twice
		if ok {
			if d, ok := v.(dict); ok {
				p.trailer = append(p.trailer, d)
			}
		}
	}
	if p.locked() {
		return
	}
	for _, one := range packed {
		text := p.decode(one.s)
		n, first := p.number(one.s.dict["N"]), p.number(one.s.dict["First"])
		if n < 0 || n > maxObjects || first < 0 || first > float64(len(text)) {
			continue
		}
		index := &lexer{data: text[:int(first)]}
		for range int(n) {
			p.step()
			number, ok1 := index.next()
			offset, ok2 := index.next()
			num, ok3 := number.(float64)
			off, ok4 := offset.(float64)
			if !ok1 || !ok2 || !ok3 || !ok4 || off < 0 || off+first >= float64(len(text)) || len(p.objects) >= maxObjects {
				break
			}
			if was, ok := latest[ref(num)]; ok && was > one.at {
				continue
			}
			l := &lexer{data: text, at: int(first + off)}
			v, ok := l.next()
			// Offsets may all point at one long value.
			p.charge(l.at - int(first+off))
			if ok {
				p.objects[ref(num)], latest[ref(num)] = v, one.at
			}
		}
	}
}

// body returns the bytes of a stream that starts after the keyword at at, and
// where the file goes on.
func body(data []byte, at int, d dict) ([]byte, int) {
	if at < len(data) && data[at] == '\r' {
		at++
	}
	if at < len(data) && data[at] == '\n' {
		at++
	}
	if n, ok := d["Length"].(float64); ok && n >= 0 && n <= float64(len(data)-at) {
		end := at + int(n)
		l := &lexer{data: data, at: end}
		l.space()
		if bytes.HasPrefix(data[l.at:], []byte("endstream")) {
			return data[at:end], l.at + 9
		}
	}
	n := bytes.Index(data[at:], []byte("endstream"))
	if n < 0 {
		return data[at:], len(data)
	}
	return bytes.TrimRight(data[at:at+n], "\r\n"), at + n + 9
}

func (p *pdfFile) locked() bool {
	return slices.ContainsFunc(p.trailer, func(d dict) bool { return d["Encrypt"] != nil })
}

// get follows references.
func (p *pdfFile) get(v any) any {
	for range 16 {
		r, ok := v.(ref)
		if !ok {
			return v
		}
		v = p.objects[r]
	}
	return nil
}

func (p *pdfFile) number(v any) float64 {
	n, _ := p.get(v).(float64)
	return n
}

func (p *pdfFile) dict(v any) dict {
	switch v := p.get(v).(type) {
	case dict:
		return v
	case stream:
		return v.dict
	}
	return nil
}

func (p *pdfFile) list(v any) []any {
	l, _ := p.get(v).([]any)
	return l
}

// decode undoes the filters of a stream. What cannot be undone is empty.
func (p *pdfFile) decode(s stream) []byte {
	filters := p.list(s.dict["Filter"])
	params := p.list(s.dict["DecodeParms"])
	if f, ok := p.get(s.dict["Filter"]).(name); ok {
		filters, params = []any{f}, []any{s.dict["DecodeParms"]}
	}
	data := s.data
	for i, f := range filters {
		if i == 4 {
			return nil
		}
		var in io.Reader
		switch p.get(f) {
		case name("FlateDecode"), name("Fl"):
			z, err := zlib.NewReader(bytes.NewReader(data))
			if err != nil {
				return nil
			}
			in = z
		case name("ASCII85Decode"), name("A85"):
			text := bytes.TrimPrefix(bytes.TrimSpace(data), []byte("<~"))
			if end := bytes.Index(text, []byte("~>")); end >= 0 {
				text = text[:end]
			}
			in = ascii85.NewDecoder(bytes.NewReader(text))
		case name("ASCIIHexDecode"), name("AHx"):
			l := &lexer{data: data, at: -1}
			in = bytes.NewReader(l.hex())
		default:
			return nil
		}
		room := min(maxOneOut, maxUnpack-p.unpacked)
		// What a cut stream still gives is used.
		out, _ := io.ReadAll(io.LimitReader(in, int64(room)))
		p.unpacked += len(out)
		if len(out) >= room {
			panic(errFull)
		}
		data = out
		if i < len(params) {
			data = p.unpredict(data, p.dict(params[i]))
		}
	}
	return data
}

// unpredict undoes the PNG predictors, which object streams sometimes use.
func (p *pdfFile) unpredict(data []byte, d dict) []byte {
	if d == nil || p.number(d["Predictor"]) < 10 {
		return data
	}
	row := int(cmp.Or(p.number(d["Columns"]), 1))
	if row <= 0 || row > 1<<20 {
		return nil
	}
	out := make([]byte, 0, len(data))
	above := make([]byte, row)
	for len(data) > row {
		kind, line := data[0], slices.Clone(data[1:row+1])
		data = data[row+1:]
		for i := range line {
			var left, corner byte
			if i > 0 {
				left, corner = line[i-1], above[i-1]
			}
			up := above[i]
			switch kind {
			case 1:
				line[i] += left
			case 2:
				line[i] += up
			case 3:
				line[i] += byte((int(left) + int(up)) / 2)
			case 4:
				guess := int(left) + int(up) - int(corner)
				a, b, c := abs(guess-int(left)), abs(guess-int(up)), abs(guess-int(corner))
				switch {
				case a <= b && a <= c:
					line[i] += left
				case b <= c:
					line[i] += up
				default:
					line[i] += corner
				}
			}
		}
		out, above = append(out, line...), line
	}
	return out
}

func abs(n int) int { return max(n, -n) }

type page struct {
	contents any
	res      dict
}

// pages returns the pages in the order of the page tree, or in the order of
// their numbers when the tree is lost.
func (p *pdfFile) pages() []page {
	var found []page
	seen := map[ref]bool{}
	var walk func(v any, res dict, depth int)
	walk = func(v any, res dict, depth int) {
		p.step()
		if r, ok := v.(ref); ok {
			if seen[r] {
				return
			}
			seen[r] = true
		}
		d := p.dict(v)
		if d == nil || depth > maxNesting || len(found) >= maxObjects {
			return
		}
		if own := p.dict(d["Resources"]); own != nil {
			res = own
		}
		if kids := p.list(d["Kids"]); kids != nil {
			for _, kid := range kids {
				walk(kid, res, depth+1)
			}
		} else if d["Type"] != name("Pages") {
			found = append(found, page{d["Contents"], res})
		}
	}
	numbers := make([]ref, 0, len(p.objects))
	for r := range p.objects {
		numbers = append(numbers, r)
	}
	slices.Sort(numbers)
	for _, r := range numbers {
		if d := p.dict(r); d["Type"] == name("Catalog") {
			clear(seen)
			found = found[:0]
			walk(d["Pages"], nil, 0)
		}
	}
	if len(found) == 0 {
		for _, r := range numbers {
			if d := p.dict(r); d["Type"] == name("Page") {
				found = append(found, page{d["Contents"], p.dict(d["Resources"])})
			}
		}
	}
	return found
}
