package doctext

// The text of the pages: the operators that show strings, where they put
// them, and what the codes of each font stand for.

import (
	"bytes"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/unicode/norm"
)

const (
	maxForms = 8       // forms drawn inside forms
	maxMaps  = 1 << 17 // codes of all the maps of a document
)

type matrix [6]float64

var identity = matrix{1, 0, 0, 1, 0, 0}

func (m matrix) then(n matrix) matrix {
	return matrix{
		m[0]*n[0] + m[1]*n[2], m[0]*n[1] + m[1]*n[3],
		m[2]*n[0] + m[3]*n[2], m[2]*n[1] + m[3]*n[3],
		m[4]*n[0] + m[5]*n[2] + n[4], m[4]*n[1] + m[5]*n[3] + n[5],
	}
}

type font struct {
	two       bool // codes are two bytes
	unicode   map[int]string
	encoding  *[256]string
	ucs       bool // codes are UCS-2 already
	widths    map[int]float64
	otherwise float64
}

type graphics struct {
	ctm                              matrix
	font                             *font
	size, char, word, stretch, above float64
}

type shown struct {
	*pdfFile
	fonts map[ref]*font
	maps  int
	// where the last glyph ended
	x, y float64
	any  bool
	// joining is set after a word was split over two lines: the line ends when
	// the word does.
	joining bool
}

func (w *writer) pdf(data []byte) error {
	if !bytes.Contains(data[:min(len(data), 1024)], []byte("%PDF-")) {
		return ErrDamaged
	}
	p := &pdfFile{writer: w, objects: map[ref]any{}}
	p.load(data)
	if p.locked() {
		return ErrLocked
	}
	pages := p.pages()
	if len(pages) == 0 {
		return ErrDamaged
	}
	s := &shown{pdfFile: p, fonts: map[ref]*font{}}
	for i, page := range pages {
		w.at("page " + strconv.Itoa(i+1))
		var content []byte
		parts := p.list(page.contents)
		if parts == nil {
			parts = []any{page.contents}
		}
		for _, part := range parts {
			if st, ok := p.get(part).(stream); ok {
				content = append(append(content, p.decode(st)...), '\n')
			}
		}
		s.any, s.joining = false, false
		s.run(content, page.res, graphics{ctm: identity, stretch: 1}, 0)
		w.sep('\n')
	}
	logical(w.text)
	return nil
}

// logical turns the runs of Arabic and Hebrew around, which a page holds in
// the order they are seen. No byte moves out of its run, so places stay right.
func logical(text []byte) {
	rtl := func(r rune) bool {
		return r >= 0x590 && r < 0x8ff && !unicode.IsDigit(r) || r >= 0xfb1d && r <= 0xfdff || r >= 0xfe70 && r <= 0xfeff
	}
	for at := 0; at < len(text); {
		r, n := utf8.DecodeRune(text[at:])
		if !rtl(r) {
			at += n
			continue
		}
		// The run goes on over spaces and punctuation to its last such letter.
		end := at + n
		for i := end; i < len(text); {
			r, n := utf8.DecodeRune(text[i:])
			if r == '\n' || !rtl(r) && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
				break
			}
			if i += n; rtl(r) {
				end = i
			}
		}
		run := []rune(string(text[at:end]))
		slices.Reverse(run)
		copy(text[at:end], string(run))
		at = end
	}
}

func (s *shown) run(content []byte, res dict, g graphics, depth int) {
	l := &lexer{data: content}
	var args []any
	var saved []graphics
	tm, line := identity, identity
	num := func(i int) float64 {
		if n := len(args) - i; n >= 0 && n < len(args) {
			v, _ := args[n].(float64)
			return v
		}
		return 0
	}
	move := func(x, y float64) {
		line = matrix{1, 0, 0, 1, x, y}.then(line)
		tm = line
	}
	show := func(v any) {
		if text, ok := v.([]byte); ok {
			tm = s.show(text, tm, g)
		}
	}
	for {
		s.step()
		v, ok := l.next()
		if !ok {
			return
		}
		o, isOp := v.(op)
		if !isOp {
			if len(args) < 64 {
				args = append(args, v)
			}
			continue
		}
		switch o {
		case "q":
			if len(saved) < 256 {
				saved = append(saved, g)
			}
		case "Q":
			if n := len(saved); n > 0 {
				g, saved = saved[n-1], saved[:n-1]
			}
		case "cm":
			g.ctm = matrix{num(6), num(5), num(4), num(3), num(2), num(1)}.then(g.ctm)
		case "BT":
			tm, line = identity, identity
		case "Tf":
			if len(args) >= 2 {
				if n, ok := args[len(args)-2].(name); ok {
					g.font, g.size = s.font(s.dict(res["Font"])[n]), num(1)
				}
			}
		case "Tc":
			g.char = num(1)
		case "Tw":
			g.word = num(1)
		case "Tz":
			g.stretch = num(1) / 100
		case "TL":
			g.above = num(1)
		case "Td":
			move(num(2), num(1))
		case "TD":
			g.above = -num(1)
			move(num(2), num(1))
		case "Tm":
			line = matrix{num(6), num(5), num(4), num(3), num(2), num(1)}
			tm = line
		case "T*":
			move(0, -g.above)
		case "Tj":
			if len(args) > 0 {
				show(args[len(args)-1])
			}
		case "'", "\"":
			if o == "\"" {
				g.word, g.char = num(3), num(2)
			}
			move(0, -g.above)
			if len(args) > 0 {
				show(args[len(args)-1])
			}
		case "TJ":
			if len(args) > 0 {
				list, _ := args[len(args)-1].([]any)
				for _, item := range list {
					if n, ok := item.(float64); ok {
						tm = matrix{1, 0, 0, 1, -n / 1000 * g.size * g.stretch, 0}.then(tm)
					} else {
						show(item)
					}
				}
			}
		case "BI":
			skipImage(l)
		case "Do":
			if len(args) > 0 && depth < maxForms {
				if n, ok := args[len(args)-1].(name); ok {
					s.form(s.dict(res["XObject"])[n], res, g, depth)
				}
			}
		}
		args = args[:0]
	}
}

func (s *shown) form(v any, res dict, g graphics, depth int) {
	st, ok := s.get(v).(stream)
	if !ok || st.dict["Subtype"] != name("Form") {
		return
	}
	if m := s.list(st.dict["Matrix"]); len(m) == 6 {
		var own matrix
		for i := range own {
			own[i] = s.number(m[i])
		}
		g.ctm = own.then(g.ctm)
	}
	if own := s.dict(st.dict["Resources"]); own != nil {
		res = own
	}
	// Each drawing is unpacked again, and costs something even when it is small,
	// so that forms that draw forms soon reach the limit.
	s.charge(4096)
	s.run(s.decode(st), res, g, depth+1)
}

// skipImage passes over the bytes of an image inside a content stream.
func skipImage(l *lexer) {
	for l.at < len(l.data) {
		i := bytes.Index(l.data[l.at:], []byte("EI"))
		if i < 0 {
			l.at = len(l.data)
			return
		}
		l.at += i + 2
		if before, after := l.at-3, l.at; before >= 0 && isSpace(l.data[before]) && (after == len(l.data) || isSpace(l.data[after])) {
			return
		}
	}
}

// show writes one string. A gap before a glyph becomes a space or a line.
func (s *shown) show(text []byte, tm matrix, g graphics) matrix {
	f := g.font
	if f == nil {
		f = &font{otherwise: 500}
	}
	step := 1
	if f.two {
		step = 2
	}
	for i := 0; i+step <= len(text); i += step {
		s.step()
		code := int(text[i])
		if f.two {
			code = code<<8 | int(text[i+1])
		}
		m := tm.then(g.ctm)
		x, y := m[4], m[5]
		size := math.Abs(g.size) * math.Hypot(m[2], m[3])
		out := f.text(code)
		if s.any && size > 0 {
			dx, dy := x-s.x, y-s.y
			long := math.Hypot(m[0], m[1])
			if long == 0 {
				long = 1
			}
			along, across := (dx*m[0]+dy*m[1])/long, (dy*m[0]-dx*m[1])/long
			switch {
			case math.Abs(across) > 0.6*size:
				s.newLine(out)
			case along > 0.16*size || along < -size:
				s.space()
			}
		}
		s.put(out)
		width, ok := f.widths[code]
		if !ok {
			width = f.otherwise
		}
		advance := width/1000*g.size + g.char
		if code == ' ' && !f.two {
			advance += g.word
		}
		tm = matrix{1, 0, 0, 1, advance * g.stretch, 0}.then(tm)
		end := tm.then(g.ctm)
		s.x, s.y, s.any = end[4], end[5], true
	}
	return tm
}

func (s *shown) space() {
	if s.joining {
		s.joining = false
		s.sep('\n')
		return
	}
	s.sep(' ')
}

// newLine ends a line, and joins a word that was split with a hyphen.
func (s *shown) newLine(next string) {
	s.joining = false
	if n := len(s.text); n >= 2 && s.text[n-1] == '-' {
		before, _ := utf8.DecodeLastRune(s.text[:n-1])
		after, _ := utf8.DecodeRuneInString(next)
		if unicode.IsLower(before) && unicode.IsLower(after) {
			s.text, s.joining = s.text[:n-1], true
			return
		}
	}
	s.sep('\n')
}

var ligatures = strings.NewReplacer("ﬀ", "ff", "ﬁ", "fi", "ﬂ", "fl", "ﬃ", "ffi", "ﬄ", "ffl", " ", " ", "­", "")

func (s *shown) put(out string) {
	if out == "" {
		return
	}
	if out[0] >= utf8.RuneSelf {
		out = ligatures.Replace(out)
	}
	if strings.TrimSpace(out) == "" {
		s.space()
		return
	}
	s.write(out)
}

func (f *font) text(code int) string {
	if u, ok := f.unicode[code]; ok {
		return u
	}
	switch {
	case f.ucs:
		return string(rune(code))
	case f.two:
		return "�"
	case f.encoding != nil && f.encoding[code&255] != "":
		return f.encoding[code&255]
	case code >= 0x20 && code < 0x7f:
		return string(rune(code))
	case code >= 0x0b && code <= 0x0f:
		// Where TeX keeps its ligatures.
		return [...]string{"ff", "fi", "fl", "ffi", "ffl"}[code-0x0b]
	case code == '\t' || code == '\n' || code == '\r':
		return " "
	}
	return "�"
}

func (s *shown) font(v any) *font {
	r, isRef := v.(ref)
	if f := s.fonts[r]; isRef && f != nil {
		return f
	}
	d := s.dict(v)
	f := &font{otherwise: 500, widths: map[int]float64{}}
	if base, _ := s.get(d["BaseFont"]).(name); strings.Contains(string(base), "Courier") {
		f.otherwise = 600
	}
	if d["Subtype"] == name("Type0") {
		s.composite(f, d)
	} else {
		s.simple(f, d)
	}
	if st, ok := s.get(d["ToUnicode"]).(stream); ok {
		f.unicode = s.toUnicode(s.decode(st))
	}
	if isRef {
		s.fonts[r] = f
	}
	return f
}

func (s *shown) composite(f *font, d dict) {
	f.two, f.otherwise = true, 1000
	if n, ok := s.get(d["Encoding"]).(name); ok {
		f.ucs = strings.Contains(string(n), "UCS2") || strings.Contains(string(n), "UTF16")
	}
	kids := s.list(d["DescendantFonts"])
	if len(kids) == 0 {
		return
	}
	kid := s.dict(kids[0])
	if w, ok := s.get(kid["DW"]).(float64); ok {
		f.otherwise = w
	}
	list := s.list(kid["W"])
	// Either "first [w1 w2 ...]" or "first last w".
	for i := 0; i+1 < len(list) && len(f.widths) < 1<<16; {
		first := int(s.number(list[i]))
		if each := s.list(list[i+1]); each != nil {
			for k, w := range each[:min(len(each), 1<<16)] {
				f.widths[first+k] = s.number(w)
			}
			i += 2
			continue
		}
		if i+2 >= len(list) {
			break
		}
		last, w := int(s.number(list[i+1])), s.number(list[i+2])
		for c := first; c <= last && c-first < 1<<16 && len(f.widths) < 1<<16; c++ {
			s.step()
			f.widths[c] = w
		}
		i += 3
	}
}

func (s *shown) simple(f *font, d dict) {
	first := int(s.number(d["FirstChar"]))
	widths := s.list(d["Widths"])
	for i, w := range widths[:min(len(widths), 256)] {
		f.widths[first+i] = s.number(w)
	}
	// The widths of a Type3 font are in units of its own.
	if m := s.list(d["FontMatrix"]); len(m) == 6 {
		for c, w := range f.widths {
			f.widths[c] = w * s.number(m[0]) * 1000
		}
	}
	var base name
	var differences []any
	switch e := s.get(d["Encoding"]).(type) {
	case name:
		base = e
	case dict:
		base, _ = s.get(e["BaseEncoding"]).(name)
		differences = s.list(e["Differences"])
	}
	var table *charmap.Charmap
	switch base {
	case "WinAnsiEncoding":
		table = charmap.Windows1252
	case "MacRomanEncoding":
		table = charmap.Macintosh
	}
	if table == nil && differences == nil {
		return
	}
	f.encoding = new([256]string)
	if table != nil {
		for c := 0x20; c < 256; c++ {
			if r := table.DecodeByte(byte(c)); r != utf8.RuneError && !unicode.IsControl(r) {
				f.encoding[c] = string(r)
			}
		}
	}
	code := 0
	for _, item := range differences {
		switch item := item.(type) {
		case float64:
			code = int(item)
		case name:
			if code >= 0 && code < 256 {
				if f.encoding[code] = glyph(string(item)); f.encoding[code] == "" {
					f.encoding[code] = "�"
				}
			}
			code++
		}
	}
}

// toUnicode reads the pairs and ranges of a ToUnicode map.
func (s *shown) toUnicode(data []byte) map[int]string {
	m := map[int]string{}
	l := &lexer{data: data}
	var args []any
	code := func(v any) (int, bool) {
		b, ok := v.([]byte)
		if !ok || len(b) == 0 || len(b) > 4 {
			return 0, false
		}
		n := 0
		for _, c := range b {
			n = n<<8 | int(c)
		}
		return n, true
	}
	set := func(c int, u []byte) {
		s.step()
		if s.maps >= maxMaps || len(u) > 32 {
			return
		}
		s.maps++
		units := make([]uint16, len(u)/2)
		for i := range units {
			units[i] = uint16(u[2*i])<<8 | uint16(u[2*i+1])
		}
		if text := string(utf16.Decode(units)); text != "" && text != "\x00" {
			m[c] = text
		}
	}
	for {
		s.step()
		v, ok := l.next()
		if !ok {
			return m
		}
		switch v {
		case op("beginbfchar"), op("beginbfrange"):
			args = args[:0]
		case op("endbfchar"):
			for _, p := range pairs(args) {
				c, ok := code(p[0])
				u, ok2 := p[1].([]byte)
				if ok && ok2 {
					set(c, u)
				}
			}
			args = args[:0]
		case op("endbfrange"):
			for i := 0; i+2 < len(args); i += 3 {
				lo, ok1 := code(args[i])
				hi, ok2 := code(args[i+1])
				if !ok1 || !ok2 || hi < lo || hi-lo > 0xffff {
					continue
				}
				switch dst := args[i+2].(type) {
				case []byte:
					u := bytes.Clone(dst)
					for c := lo; c <= hi && len(u) >= 2 && s.maps < maxMaps; c++ {
						set(c, u)
						u[len(u)-1]++
					}
				case []any:
					for k, one := range dst {
						if u, ok := one.([]byte); ok && lo+k <= hi {
							set(lo+k, u)
						}
					}
				}
			}
			args = args[:0]
		default:
			if len(args) < 1<<16 {
				args = append(args, v)
			}
		}
	}
}

var glyphs = map[string]string{
	"space": " ", "exclam": "!", "quotedbl": `"`, "numbersign": "#", "dollar": "$", "percent": "%", "ampersand": "&",
	"quotesingle": "'", "quoteright": "'", "quoteleft": "'", "parenleft": "(", "parenright": ")", "asterisk": "*",
	"plus": "+", "comma": ",", "hyphen": "-", "minus": "-", "period": ".", "slash": "/", "zero": "0", "one": "1",
	"two": "2", "three": "3", "four": "4", "five": "5", "six": "6", "seven": "7", "eight": "8", "nine": "9",
	"colon": ":", "semicolon": ";", "less": "<", "equal": "=", "greater": ">", "question": "?", "at": "@",
	"bracketleft": "[", "backslash": `\`, "bracketright": "]", "asciicircum": "^", "underscore": "_", "grave": "`",
	"braceleft": "{", "bar": "|", "braceright": "}", "asciitilde": "~", "quotedblleft": `"`, "quotedblright": `"`,
	"endash": "-", "emdash": "-", "bullet": "*", "ellipsis": "...", "fi": "fi", "fl": "fl", "ff": "ff", "ffi": "ffi",
	"ffl": "ffl", "germandbls": "ß", "ae": "æ", "AE": "Æ", "oe": "œ", "OE": "Œ", "oslash": "ø", "Oslash": "Ø",
	"dotlessi": "i", "degree": "°", "section": "§", "copyright": "©", "registered": "®", "sterling": "£", "Euro": "€",
	"yen": "¥", "multiply": "×", "divide": "÷", "plusminus": "±", "periodcentered": "·", "nbspace": " ",
}

var accents = map[string]string{
	"acute": "́", "grave": "̀", "circumflex": "̂", "dieresis": "̈", "tilde": "̃",
	"ring": "̊", "cedilla": "̧", "caron": "̌", "macron": "̄", "breve": "̆", "ogonek": "̨",
}

// glyph returns the text of a glyph name, or "" for one that says nothing.
func glyph(n string) string {
	n, _, _ = strings.Cut(n, ".")
	if u, ok := glyphs[n]; ok {
		return u
	}
	if len(n) == 1 {
		return n
	}
	if hex, ok := strings.CutPrefix(n, "uni"); ok && len(hex) >= 4 {
		var out []rune
		for ; len(hex) >= 4 && len(out) < 8; hex = hex[4:] {
			v, err := strconv.ParseUint(hex[:4], 16, 16)
			if err != nil {
				return ""
			}
			out = append(out, rune(v))
		}
		return string(out)
	}
	if hex, ok := strings.CutPrefix(n, "u"); ok && len(hex) >= 4 && len(hex) <= 6 {
		if v, err := strconv.ParseUint(hex, 16, 32); err == nil {
			return string(rune(v))
		}
	}
	if n == "" { // .notdef
		return ""
	}
	if mark, ok := accents[n[1:]]; ok {
		return norm.NFC.String(n[:1] + mark)
	}
	return ""
}
