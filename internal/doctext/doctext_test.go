package doctext

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// zipped makes a zip of pairs of name and content.
func zipped(t testing.TB, parts ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for i := 0; i < len(parts); i += 2 {
		f, err := z.Create(parts[i])
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(parts[i+1]))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// somePDF makes a PDF of pages with these content streams, with a Helvetica
// font as F1 and, if given, a ToUnicode map for it.
func somePDF(toUnicode string, pages ...string) []byte {
	var b bytes.Buffer
	obj := func(n int, body string) { fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", n, body) }
	stream := func(n int, data string) {
		var z bytes.Buffer
		w := zlib.NewWriter(&z)
		w.Write([]byte(data))
		w.Close()
		obj(n, fmt.Sprintf("<< /Length %d /Filter /FlateDecode >>\nstream\n%s\nendstream", z.Len(), z.String()))
	}
	b.WriteString("%PDF-1.7\n")
	var kids []string
	for i := range pages {
		kids = append(kids, fmt.Sprintf("%d 0 R", 10+2*i))
	}
	obj(1, "<< /Type /Catalog /Pages 2 0 R >>")
	obj(2, fmt.Sprintf("<< /Type /Pages /Count %d /Kids [%s] /Resources << /Font << /F1 3 0 R >> >> >>", len(pages), strings.Join(kids, " ")))
	font := "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding << /Differences [1 /eacute /fi /uni4E2D 200 /.notdef /g] >>"
	if toUnicode != "" {
		font += " /ToUnicode 4 0 R"
		stream(4, toUnicode)
	}
	obj(3, font+" >>")
	for i, content := range pages {
		obj(10+2*i, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /Contents %d 0 R >>", 11+2*i))
		stream(11+2*i, content)
	}
	b.WriteString("trailer\n<< /Root 1 0 R >>\n%%EOF\n")
	return b.Bytes()
}

// place returns the place of the first occurrence of a word.
func place(t testing.TB, d Doc, word string) string {
	t.Helper()
	at := strings.Index(d.Text, word)
	if at < 0 {
		t.Fatalf("%q is not in %q", word, d.Text)
	}
	name := ""
	for _, p := range d.Places {
		if p.At <= at {
			name = p.Name
		}
	}
	return name
}

func TestFilesMadeByOtherPrograms(t *testing.T) {
	for _, name := range []string{"textutil.docx", "cups.pdf", "quartz.pdf"} {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		d, err := Text(name, data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := strings.Join(strings.Fields(d.Text), " ")
		for _, want := range []string{"Budget review", "connection timeout", "outage"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s: no %q in %q", name, want, got)
			}
		}
		if name == "quartz.pdf" && (place(t, d, "Budget") != "page 1" || place(t, d, "outage") != "page 2" || !strings.Contains(got, "extraordinarily")) {
			t.Errorf("%s: %q %+v", name, got, d.Places)
		}
	}
}

func TestPresentation(t *testing.T) {
	slide := func(text string) string {
		return `<p:sld xmlns:a="a" xmlns:p="p"><a:p><a:r><a:t>` + text + `</a:t></a:r></a:p></p:sld>`
	}
	rel := func(pairs ...string) string {
		out := "<Relationships>"
		for i := 0; i < len(pairs); i += 2 {
			out += fmt.Sprintf(`<Relationship Id="%s" Target="%s"/>`, pairs[i], pairs[i+1])
		}
		return out + "</Relationships>"
	}
	d, err := Text("talk.PPTX", zipped(t,
		"ppt/presentation.xml", `<p:presentation xmlns:p="p" xmlns:r="r"><p:sldIdLst><p:sldId id="1" r:id="b"/><p:sldId id="2" r:id="a"/></p:sldIdLst></p:presentation>`,
		"ppt/_rels/presentation.xml.rels", rel("a", "slides/slide1.xml", "b", "slides/slide2.xml"),
		"ppt/slides/slide1.xml", slide("second shown"),
		"ppt/slides/slide2.xml", slide("first shown"),
		"ppt/slides/_rels/slide1.xml.rels", rel("n", "../notesSlides/notesSlide1.xml"),
		"ppt/notesSlides/notesSlide1.xml", slide("say this"),
	))
	if err != nil {
		t.Fatal(err)
	}
	if d.Format != "pptx" || d.Text != "first shown\nsecond shown\nsay this\n" {
		t.Errorf("%q %q", d.Format, d.Text)
	}
	for word, want := range map[string]string{"first": "slide 1", "second": "slide 2", "say": "slide 2 notes"} {
		if got := place(t, d, word); got != want {
			t.Errorf("%s: %q, want %q", word, got, want)
		}
	}
}

func TestSpreadsheet(t *testing.T) {
	d, err := Text("money.xlsx", zipped(t,
		"xl/workbook.xml", `<workbook xmlns:r="r"><sheets><sheet name="Budget" sheetId="1" r:id="a"/><sheet name="Notes" sheetId="2" r:id="b"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels", `<Relationships><Relationship Id="a" Target="worksheets/sheet1.xml"/><Relationship Id="b" Target="/xl/worksheets/sheet2.xml"/></Relationships>`,
		"xl/sharedStrings.xml", `<sst><si><t>Marketing</t></si><si><r><t>Trav</t></r><r><t>el</t></r><rPh><t>no</t></rPh></si></sst>`,
		"xl/worksheets/sheet1.xml", `<worksheet><sheetData><row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1"><v>1200</v></c></row><row r="7"><c r="B7" t="s"><v>1</v></c><c r="C7" t="s"><v>99</v></c></row></sheetData></worksheet>`,
		"xl/worksheets/sheet2.xml", `<worksheet><sheetData><row><c r="A1" t="inlineStr"><is><t>two
lines</t><rPh sb="0" eb="3"><t>phonetic guide</t></rPh></is></c><c r="B1" t="b"><v>1</v></c></row><row><c><v>7</v></c><c><v/></c><c><v>9</v></c><c r="F3"><v>11</v></c><c><v>12</v></c></row></sheetData></worksheet>`,
	))
	if err != nil {
		t.Fatal(err)
	}
	if want := "Marketing\t1200\n\tTravel\ntwo lines\tTRUE\n7\t\t9\t\t\t11\t12\n"; d.Text != want {
		t.Errorf("%q, want %q", d.Text, want)
	}
	for word, want := range map[string]string{"Marketing": "Budget!A1", "1200": "Budget!B1", "Travel": "Budget!B7", "lines": "Notes!A1"} {
		if got := place(t, d, word); got != want {
			t.Errorf("%s: %q, want %q", word, got, want)
		}
	}
}

func TestPDFText(t *testing.T) {
	d, err := Text("a.pdf", somePDF("",
		"BT /F1 10 Tf 50 700 Td [(con) 20 (nec) -400 (tion)] TJ 0 -14 Td (caf\\001 \\002nal \\003) Tj ET",
		"BT /F1 10 Tf 1 0 0 1 50 700 Tm (re-) Tj 0 -12 Td (port) Tj (ing) Tj 90 0 Td (apart) Tj 0 -12 Td <6e657874> ' ET",
	))
	if err != nil {
		t.Fatal(err)
	}
	if want := "connec tion\ncafé final 中\nreporting\napart\nnext\n"; d.Text != want {
		t.Errorf("%q, want %q", d.Text, want)
	}
	if got := place(t, d, "apart"); got != "page 2" {
		t.Errorf("place %q", got)
	}

	mapped, err := Text("b.pdf", somePDF("1 begincodespacerange <00> <ff> endcodespacerange 1 beginbfchar <41> <03A9> endbfchar 2 beginbfrange <61> <63> <0078> <64> <65> [<0051> <00660069>] endbfrange",
		"BT /F1 10 Tf 50 700 Td (A abcde) Tj ET"))
	if err != nil || mapped.Text != "Ω xyzQfi\n" {
		t.Errorf("%q %v", mapped.Text, err)
	}

	hebrew, err := Text("c.pdf", somePDF("1 beginbfrange <61> <63> <05D0> endbfrange", "BT /F1 10 Tf 50 700 Td (cb a 12) Tj ET"))
	if err != nil || hebrew.Text != "א בג 12\n" {
		t.Errorf("%q %v", hebrew.Text, err)
	}
}

func TestRefused(t *testing.T) {
	locked := append(somePDF("", "BT /F1 10 Tf (secret) Tj ET"), []byte("trailer\n<< /Encrypt 9 0 R >>\n")...)
	old := []byte("\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1 with a password")
	deep := strings.Repeat("<a>", 100_000) + strings.Repeat("</a>", 100_000)
	for what, c := range map[string]struct {
		name string
		data []byte
		want error
	}{
		"locked pdf":      {"a.pdf", locked, ErrLocked},
		"locked docx":     {"a.docx", old, ErrLocked},
		"not a zip":       {"a.docx", []byte("hello"), ErrDamaged},
		"not a document":  {"a.docx", zipped(t, "other.xml", "<a/>"), ErrDamaged},
		"broken xml":      {"a.docx", zipped(t, "word/document.xml", "<w:p><w:t>x</w:p>"), ErrDamaged},
		"cut xml":         {"a.docx", zipped(t, "word/document.xml", "<w:p><w:t>x"), ErrDamaged},
		"deep xml":        {"a.docx", zipped(t, "word/document.xml", deep), ErrDamaged},
		"not a pdf":       {"a.pdf", []byte("hello"), ErrDamaged},
		"no pages":        {"a.pdf", []byte("%PDF-1.4\n"), ErrDamaged},
		"no text":         {"a.pdf", somePDF("", "0 0 10 10 re f"), ErrNoText},
		"unmapped glyphs": {"a.pdf", somePDF("", "BT /F1 10 Tf <80818283848586> Tj (a) Tj ET"), ErrNoText},
		"marks only":      {"a.pdf", somePDF("", "BT /F1 10 Tf ([]{}!?#$%&*+=<>~^`|@ a) Tj ET"), ErrNoText},
		"empty docx":      {"a.docx", zipped(t, "word/document.xml", "<w:document/>"), ErrNoText},
		"unknown kind":    {"a.txt", []byte("hello"), ErrNoText},
	} {
		if _, err := Text(c.name, c.data); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", what, err, c.want)
		}
	}
}

// Bombs of every kind end with what was read, or with an error, and soon.
func TestBounded(t *testing.T) {
	big := strings.Repeat("word ", 8<<20) // 40 MiB that packs to little
	forms := somePDF("", "BT /F1 9 Tf (once) Tj ET /X Do")
	forms = bytes.Replace(forms, []byte("/Font << /F1 3 0 R >>"), []byte("/Font << /F1 3 0 R >> /XObject << /X 50 0 R >>"), 1)
	forms = append(forms, []byte("50 0 obj\n<< /Subtype /Form /Resources << /XObject << /X 50 0 R >> /Font << /F1 3 0 R >> >> >>\nstream\n"+strings.Repeat("/X Do ", 50)+"\nendstream\nendobj\n")...)
	nested := []byte("%PDF-1.4\n1 0 obj\n" + strings.Repeat("[", 1<<20) + "\nendobj\n")
	cycle := bytes.Replace(somePDF("", "BT /F1 9 Tf (x) Tj ET"), []byte("/Kids [10 0 R]"), []byte("/Kids [2 0 R 2 0 R]"), 1)
	for what, c := range map[string]struct {
		name string
		data []byte
	}{
		"a page tree in a circle": {"a.pdf", cycle},
		"a long part":             {"a.docx", zipped(t, "word/document.xml", "<w:p><w:t>"+big+"</w:t></w:p>")},
		"many cells":              {"a.xlsx", zipped(t, "xl/workbook.xml", `<a xmlns:r="r"><sheet name="s" r:id="a"/></a>`, "xl/_rels/workbook.xml.rels", `<a><Relationship Id="a" Target="s.xml"/></a>`, "xl/s.xml", "<a>"+strings.Repeat(`<row><c r="IV1"><v>1</v></c></row>`, 300_000)+"</a>")},
		"a long stream":           {"a.pdf", somePDF("", "BT /F1 10 Tf ("+big+") Tj ET")},
		"forms in forms":          {"a.pdf", forms},
		"deep arrays":             {"a.pdf", nested},
		"a huge bfrange":          {"a.pdf", somePDF(strings.Repeat("1 beginbfrange <00000000> <0000ffff> <0041> endbfrange ", 2000), "BT /F1 10 Tf (abc) Tj ET")},
		"unclosed brackets":       {"a.pdf", []byte("%PDF\n" + strings.Repeat("1 0 obj << /A ", 100_000))},
	} {
		start := time.Now()
		d, err := Text(c.name, c.data)
		// Each is stopped by a limit on the work, well before the time limit.
		if took := time.Since(start); took > 2*maxTime || errors.Is(err, ErrTooLong) {
			t.Errorf("%s took %v: %v", what, took, err)
		}
		if len(d.Text) > maxText || !utf8.ValidString(d.Text) {
			t.Errorf("%s: %d bytes, %v", what, len(d.Text), err)
		}
	}
}

func seeds(t testing.TB) map[string][]byte {
	out := map[string][]byte{
		"a.pdf":  somePDF("1 beginbfchar <41> <0042> endbfchar", "q 1 0 0 1 0 0 cm BT /F1 9 Tf 1 2 Td (A short text) Tj [(a) -300 (b)] TJ T* (x) ' ET Q BI /W 1 ID xx EI"),
		"a.docx": zipped(t, "word/document.xml", "<w:p><w:r><w:t>some words</w:t><w:tab/></w:r></w:p>"),
		"a.pptx": zipped(t, "ppt/slides/slide1.xml", "<a:p><a:t>some words</a:t></a:p>"),
		"a.xlsx": zipped(t, "xl/workbook.xml", `<a xmlns:r="r"><sheet name="s" r:id="a"/></a>`, "xl/_rels/workbook.xml.rels", `<a><Relationship Id="a" Target="s.xml"/></a>`, "xl/sharedStrings.xml", "<si><t>one</t></si>", "xl/s.xml", `<row><c r="B2" t="s"><v>0</v></c></row>`),
	}
	for _, name := range []string{"textutil.docx", "cups.pdf", "quartz.pdf"} {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		out["b"+filepath.Ext(name)] = data
	}
	return out
}

func TestMismatchedWordTags(t *testing.T) {
	_, err := Text("broken.docx", zipped(t,
		"word/document.xml", `<document><p><t>Hello</p></t></document>`,
	))
	if err != ErrDamaged {
		t.Fatalf("got %v, want ErrDamaged", err)
	}
}

// Damage of every kind is an error or some text, never a crash.
func TestDamaged(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 1))
	for name, good := range seeds(t) {
		for range 150 {
			data := bytes.Clone(good)
			switch r.IntN(4) {
			case 0:
				data = data[:r.IntN(len(data))]
			case 1:
				for range 1 + r.IntN(20) {
					data[r.IntN(len(data))] ^= byte(1 + r.IntN(255))
				}
			case 2:
				at := r.IntN(len(data))
				copy(data[at:], data[r.IntN(len(data)):])
			default:
				at := r.IntN(len(data))
				data = append(data[:at:at], data[r.IntN(len(data)):]...)
			}
			d, err := Text(name, data)
			if err == nil && (d.Text == "" || !utf8.ValidString(d.Text) || len(d.Text) > maxText) {
				t.Fatalf("%s: %q", name, d.Text)
			}
		}
	}
}

func fuzz(f *testing.F, ext string) {
	for name, data := range seeds(f) {
		if filepath.Ext(name) == ext {
			f.Add(data)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		d, err := Text("f"+ext, data)
		if err != nil {
			return
		}
		if d.Text == "" || !utf8.ValidString(d.Text) || len(d.Text) > maxText {
			t.Fatalf("%q", d.Text)
		}
		last := 0
		for _, p := range d.Places {
			if p.At < last || p.At >= len(d.Text) {
				t.Fatalf("place %+v in %d bytes", p, len(d.Text))
			}
			last = p.At
		}
	})
}

func FuzzPDF(f *testing.F)  { fuzz(f, ".pdf") }
func FuzzDOCX(f *testing.F) { fuzz(f, ".docx") }
func FuzzPPTX(f *testing.F) { fuzz(f, ".pptx") }
func FuzzXLSX(f *testing.F) { fuzz(f, ".xlsx") }
