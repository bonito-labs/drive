// Package doctext takes the text out of documents. Every input is treated as
// hostile: what is read, unpacked and returned is bounded.
package doctext

import (
	"bytes"
	"errors"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxText   = 16 << 20
	maxOneOut = 32 << 20  // one unpacked part or stream
	maxUnpack = 200 << 20 // all of them together
	maxTime   = 10 * time.Second
)

var (
	ErrDamaged = errors.New("doctext: the document is damaged")
	ErrLocked  = errors.New("doctext: the document is locked with a password")
	ErrNoText  = errors.New("doctext: the document holds no readable text")
	ErrTooLong = errors.New("doctext: the document takes too long to read")
)

// Doc is the text of a document.
type Doc struct {
	Format string // "docx", "pptx", "xlsx" or "pdf"
	Text   string
	Places []Place // in order of At
}

// Place names where the text from byte At on is, such as "page 3".
type Place struct {
	At   int
	Name string
}

// Format returns the kind of document a name stands for, or "".
func Format(name string) string {
	// Searches ask this of every file of a drive, so most names end it here.
	if n := len(name); n < 4 || name[n-1]|0x20 != 'x' && name[n-1]|0x20 != 'f' && name[n-1]|0x20 != 'm' {
		return ""
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".docx", ".docm":
		return "docx"
	case ".pptx", ".pptm":
		return "pptx"
	case ".xlsx", ".xlsm":
		return "xlsx"
	case ".pdf":
		return "pdf"
	}
	return ""
}

// Text returns the text of a document. The name says which kind it is.
func Text(name string, data []byte) (doc Doc, err error) {
	defer func() {
		switch r := recover(); r {
		case nil:
		case errFull:
		case errSlow:
			doc, err = Doc{}, ErrTooLong
		default:
			doc, err = Doc{}, ErrDamaged
		}
	}()
	format := Format(name)
	w := &writer{doc: Doc{Format: format}, deadline: time.Now().Add(maxTime)}
	switch format {
	case "pdf":
		err = w.pdf(data)
	case "docx", "pptx", "xlsx":
		// A document saved with a password is an old-style compound file.
		if bytes.HasPrefix(data, []byte("\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1")) {
			return Doc{}, ErrLocked
		}
		err = w.office(data)
	default:
		return Doc{}, ErrNoText
	}
	if err != nil && !errors.Is(err, errFull) {
		return Doc{}, err
	}
	return w.done()
}

var (
	errFull = errors.New("doctext: enough text")
	errSlow = errors.New("doctext: out of time")
)

// writer gathers the text. It panics with errFull or errSlow to stop.
type writer struct {
	doc      Doc
	text     []byte
	place    string
	unpacked int
	deadline time.Time
	steps    int
}

// step is called often enough to keep to the time limit.
func (w *writer) step() {
	if w.steps++; w.steps%1024 == 0 && time.Now().After(w.deadline) {
		panic(errSlow)
	}
}

func (w *writer) at(place string) { w.place = place }

func (w *writer) write(s string) {
	if s == "" {
		return
	}
	if n := len(w.doc.Places); w.place != "" && (n == 0 || w.doc.Places[n-1].Name != w.place) {
		w.doc.Places = append(w.doc.Places, Place{len(w.text), w.place})
	}
	if len(w.text)+len(s) > maxText {
		n := maxText - len(w.text)
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		w.text = append(w.text, s[:n]...)
		panic(errFull)
	}
	w.text = append(w.text, s...)
}

// sep ends a word or a line, once.
func (w *writer) sep(c byte) {
	if n := len(w.text); n > 0 && w.text[n-1] != '\n' && (c == '\n' || w.text[n-1] != ' ' && w.text[n-1] != '\t') {
		if n < maxText {
			w.text = append(w.text, c)
		}
	}
}

// done refuses text that is mostly not letters, as it comes of a font that
// cannot be mapped or of a scan.
func (w *writer) done() (Doc, error) {
	text := strings.ToValidUTF8(string(w.text), "�")
	letters, marks, bad := 0, 0, 0
	for _, r := range text {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			letters++
		case r == utf8.RuneError || r >= 0xe000 && r < 0xf900 || unicode.IsControl(r) && !unicode.IsSpace(r):
			bad++
		case !unicode.IsSpace(r):
			marks++
		}
	}
	// A sheet of figures and a page of formulas are far from half punctuation.
	if letters == 0 || bad*4 > letters+marks+bad || w.doc.Format == "pdf" && letters*2 < marks {
		return Doc{}, ErrNoText
	}
	w.doc.Text = text
	for n := len(w.doc.Places); n > 0 && w.doc.Places[n-1].At >= len(text); n-- {
		w.doc.Places = w.doc.Places[:n-1]
	}
	return w.doc, nil
}
