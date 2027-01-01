package doctext

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
)

const (
	maxDepth   = 256
	maxParts   = 10_000
	maxStrings = 1 << 20 // shared strings of a workbook
	maxColumns = 256     // empty cells kept as tabs in a row
)

type office struct {
	*writer
	parts map[string]*zip.File
}

func (w *writer) office(data []byte) error {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(z.File) > maxParts {
		return ErrDamaged
	}
	o := office{w, map[string]*zip.File{}}
	for _, f := range z.File {
		o.parts[f.Name] = f
	}
	switch w.doc.Format {
	case "docx":
		return o.word()
	case "pptx":
		return o.slides()
	}
	return o.sheets()
}

// part calls visit with each token of one part, in order. A missing part is
// not an error: it has no tokens.
func (o office) part(name string, visit func(xml.Token)) error {
	f := o.parts[name]
	if f == nil {
		return nil
	}
	r, err := f.Open()
	if err != nil {
		if errors.Is(err, zip.ErrAlgorithm) {
			return ErrLocked
		}
		return ErrDamaged
	}
	defer r.Close()
	limit := &io.LimitedReader{R: r, N: int64(min(maxOneOut, maxUnpack-o.unpacked))}
	start := limit.N
	defer func() { o.unpacked += int(start - limit.N) }()
	d := xml.NewDecoder(limit)
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	for depth := 0; ; {
		o.step()
		t, err := d.Token()
		switch {
		case limit.N <= 0:
			return errFull
		case err == io.EOF && depth == 0:
			return nil
		case err != nil:
			return ErrDamaged
		}
		switch t.(type) {
		case xml.StartElement:
			if depth++; depth > maxDepth {
				return ErrDamaged
			}
		case xml.EndElement:
			depth--
		}
		visit(t)
	}
}

func attr(e xml.StartElement, name string) string {
	for _, a := range e.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// flow writes the text of a part whose paragraphs are <p> and whose text is in <t>.
func (o office) flow(name string) error {
	inText := 0
	return o.part(name, func(t xml.Token) {
		switch t := t.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "t":
				inText++
			case "tab":
				o.sep('\t')
			case "br", "cr":
				o.sep('\n')
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText--
			case "p":
				o.sep('\n')
			case "tc":
				o.sep('\t')
			}
		case xml.CharData:
			if inText > 0 {
				o.write(string(t))
			}
		}
	})
}

// numbered returns the parts named prefix, a number and ".xml", by number.
func (o office) numbered(prefix string) []string {
	var found []string
	number := func(name string) int {
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".xml"))
		if err != nil || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".xml") {
			return -1
		}
		return n
	}
	for name := range o.parts {
		if number(name) >= 0 {
			found = append(found, name)
		}
	}
	slices.SortFunc(found, func(a, b string) int { return number(a) - number(b) })
	return found
}

func (o office) word() error {
	if o.parts["word/document.xml"] == nil {
		return ErrDamaged
	}
	names := []string{"word/document.xml", "word/footnotes.xml", "word/endnotes.xml", "word/comments.xml"}
	names = append(append(names, o.numbered("word/header")...), o.numbered("word/footer")...)
	for _, name := range names {
		if err := o.flow(name); err != nil {
			return err
		}
		o.sep('\n')
	}
	return nil
}

// links returns what the relations of a part point to, by id.
func (o office) links(name string) (map[string]string, error) {
	dir, file := path.Split(name)
	found := map[string]string{}
	err := o.part(dir+"_rels/"+file+".rels", func(t xml.Token) {
		if e, ok := t.(xml.StartElement); ok && e.Name.Local == "Relationship" && len(found) < maxParts {
			target := attr(e, "Target")
			if rest, ok := strings.CutPrefix(target, "/"); ok {
				found[attr(e, "Id")] = rest
			} else {
				found[attr(e, "Id")] = path.Join(dir, target)
			}
		}
	})
	return found, err
}

// listed returns the parts that the elements of a part name, in their order.
func (o office) listed(name, element string) (targets, labels []string, err error) {
	links, err := o.links(name)
	if err != nil {
		return nil, nil, err
	}
	err = o.part(name, func(t xml.Token) {
		e, ok := t.(xml.StartElement)
		if !ok || e.Name.Local != element || len(targets) >= maxParts {
			return
		}
		for _, a := range e.Attr {
			if a.Name.Local == "id" && a.Name.Space != "" && links[a.Value] != "" {
				targets, labels = append(targets, links[a.Value]), append(labels, attr(e, "name"))
			}
		}
	})
	return targets, labels, err
}

func (o office) slides() error {
	slides, _, err := o.listed("ppt/presentation.xml", "sldId")
	if err != nil {
		return err
	}
	if len(slides) == 0 {
		if slides = o.numbered("ppt/slides/slide"); len(slides) == 0 {
			return ErrDamaged
		}
	}
	for i, name := range slides {
		o.at("slide " + strconv.Itoa(i+1))
		if err := o.flow(name); err != nil {
			return err
		}
		o.sep('\n')
		links, err := o.links(name)
		if err != nil {
			return err
		}
		for _, target := range slices.Sorted(maps.Values(links)) {
			if strings.HasPrefix(target, "ppt/notesSlides/") {
				o.at("slide " + strconv.Itoa(i+1) + " notes")
				if err := o.flow(target); err != nil {
					return err
				}
				o.sep('\n')
			}
		}
	}
	return nil
}

func (o office) sheets() error {
	sheets, names, err := o.listed("xl/workbook.xml", "sheet")
	if err != nil {
		return err
	}
	if len(sheets) == 0 {
		return ErrDamaged
	}
	shared, err := o.shared()
	if err != nil {
		return err
	}
	for i, part := range sheets {
		if err := o.sheet(part, names[i], shared); err != nil {
			return err
		}
		o.sep('\n')
	}
	return nil
}

func (o office) shared() ([]string, error) {
	var list []string
	var one []byte
	inText, phonetic, total := 0, 0, 0
	err := o.part("xl/sharedStrings.xml", func(t xml.Token) {
		switch t := t.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "t":
				inText++
			case "rPh":
				phonetic++
			case "si":
				one = one[:0]
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText--
			case "rPh":
				phonetic--
			case "si":
				if len(list) < maxStrings && total+len(one) <= maxText {
					total += len(one)
					list = append(list, string(one))
				}
			}
		case xml.CharData:
			if inText > 0 && phonetic == 0 && len(one) < maxText {
				one = append(one, t...)
			}
		}
	})
	return list, err
}

// sheet writes a row as a line and keeps empty cells between as tabs.
func (o office) sheet(part, name string, shared []string) error {
	var kind, ref string
	var value []byte
	phonetic := 0
	inValue, column, next := 0, 0, 0 // column is where the row has got to, next where a cell that names none goes
	return o.part(part, func(t xml.Token) {
		switch t := t.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				column, next = 0, 0
			case "c":
				kind, ref, value = attr(t, "t"), attr(t, "r"), value[:0]
			case "v", "t":
				inValue++
			case "rPh":
				phonetic++
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v", "t":
				inValue--
			case "rPh":
				phonetic--
			case "row":
				o.sep('\n')
			case "c":
				s := string(value)
				switch kind {
				case "s":
					n, err := strconv.Atoi(strings.TrimSpace(s))
					if s = ""; err == nil && n >= 0 && n < len(shared) {
						s = shared[n]
					}
				case "b":
					s = map[string]string{"0": "FALSE", "1": "TRUE"}[s]
				}
				at := columnOf(ref, next)
				next = at + 1
				if s == "" {
					return
				}
				// Beyond the padding limit, consecutive cells still need a separator.
				if column > 0 {
					at = max(at, column+1)
				}
				for ; column < at; column++ {
					if len(o.text) < maxText {
						o.text = append(o.text, '\t')
					}
				}
				if len(ref) > 16 {
					ref = ""
				}
				o.at(name + "!" + ref)
				// A break inside a cell would end the row.
				o.write(strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(s))
			}
		case xml.CharData:
			if inValue > 0 && phonetic == 0 && len(value) < maxOneOut {
				value = append(value, t...)
			}
		}
	})
}

// columnOf reads the column of a reference such as "BC12", counted from 0.
func columnOf(ref string, or int) int {
	n := 0
	for _, c := range []byte(ref) {
		if c < 'A' || c > 'Z' || n > maxColumns {
			break
		}
		n = n*26 + int(c-'A') + 1
	}
	if n == 0 {
		return or
	}
	return min(n-1, maxColumns)
}
