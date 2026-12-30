package server

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

var (
	red  = color.RGBA{R: 0xff, A: 0xff}
	blue = color.RGBA{B: 0xff, A: 0xff}
)

// halves is red on the left and blue on the right.
func halves(w, h int) *image.RGBA {
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			m.SetRGBA(x, y, map[bool]color.RGBA{true: red, false: blue}[x < w/2])
		}
	}
	return m
}

func encoded(t *testing.T, kind string, m image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	err := map[string]func() error{
		"png":  func() error { return png.Encode(&b, m) },
		"jpeg": func() error { return jpeg.Encode(&b, m, &jpeg.Options{Quality: 95}) },
		"gif":  func() error { return gif.Encode(&b, m, nil) },
	}[kind]()
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// turned adds an EXIF orientation to a JPEG.
func turned(photo []byte, turn uint16, order binary.AppendByteOrder) []byte {
	tiff := []byte("MM\x00\x2a")
	if order == binary.AppendByteOrder(binary.LittleEndian) {
		tiff = []byte("II\x2a\x00")
	}
	tiff = order.AppendUint32(tiff, 8)
	tiff = order.AppendUint16(tiff, 1)
	tiff = order.AppendUint16(tiff, 0x0112)
	tiff = order.AppendUint16(tiff, 3)
	tiff = order.AppendUint32(tiff, 1)
	tiff = order.AppendUint16(tiff, turn)
	tiff = append(tiff, make([]byte, 6)...)
	body := append([]byte("Exif\x00\x00"), tiff...)
	out := binary.BigEndian.AppendUint16([]byte{0xff, 0xd8, 0xff, 0xe1}, uint16(len(body)+2))
	return append(append(out, body...), photo[2:]...)
}

func near(a color.Color, b color.RGBA) bool {
	r, g, bl, _ := a.RGBA()
	off := func(x uint32, y uint8) bool { d := int(x>>8) - int(y); return d > 40 || d < -40 }
	return !off(r, b.R) && !off(g, b.G) && !off(bl, b.B)
}

func (l *linking) thumb(e api.Entry, header ...string) (*http.Response, []byte) {
	l.t.Helper()
	return fetch(l.t, "GET", fmt.Sprintf("%s/v1/drives/test/thumbnails/%s?rev=%d", l.url, e.ID, e.Rev), append([]string{"Authorization", "Bearer " + l.owner}, header...)...)
}

func TestThumbnail(t *testing.T) {
	l := newLinking(t)
	photo := encoded(t, "jpeg", halves(1200, 600))
	clear := image.NewNRGBA(image.Rect(0, 0, 400, 200))
	for _, c := range []struct {
		name, kind string
		data       []byte
		w, h       int
		first      color.RGBA // near the top left
		last       color.RGBA // near the bottom right
	}{
		{"wide.jpg", "image/jpeg", photo, 320, 160, red, blue},
		{"wide.png", "image/jpeg", encoded(t, "png", halves(1200, 600)), 320, 160, red, blue},
		{"wide.gif", "image/jpeg", encoded(t, "gif", halves(1200, 600)), 320, 160, red, blue},
		{"small.png", "image/jpeg", encoded(t, "png", halves(40, 20)), 40, 20, red, blue},
		{"line.png", "image/jpeg", encoded(t, "png", halves(2000, 1)), 320, 1, red, blue},
		{"clear.png", "image/png", encoded(t, "png", clear), 320, 160, color.RGBA{}, color.RGBA{}},
		{"half turn.jpg", "image/jpeg", turned(photo, 3, binary.BigEndian), 320, 160, blue, red},
		{"right.jpg", "image/jpeg", turned(photo, 6, binary.LittleEndian), 160, 320, red, blue},
		{"left.jpg", "image/jpeg", turned(photo, 8, binary.BigEndian), 160, 320, blue, red},
		{"no such turn.jpg", "image/jpeg", turned(photo, 9, binary.BigEndian), 320, 160, red, blue},
	} {
		r, body := l.thumb(l.put(c.name, c.data))
		if r.StatusCode != 200 || r.Header.Get("Content-Type") != c.kind || r.Header.Get("Cache-Control") != "private, no-cache" {
			t.Errorf("%s: %d %v", c.name, r.StatusCode, r.Header)
			continue
		}
		m, _, err := image.Decode(bytes.NewReader(body))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		b := m.Bounds()
		if b.Dx() != c.w || b.Dy() != c.h {
			t.Errorf("%s is %v, want %d by %d", c.name, b, c.w, c.h)
		} else if !near(m.At(b.Dx()/10, b.Dy()/10), c.first) || !near(m.At(b.Dx()*9/10, b.Dy()*9/10), c.last) {
			t.Errorf("%s: the colours are in the wrong place", c.name)
		}
	}
}

func TestNoThumbnail(t *testing.T) {
	l := newLinking(t)
	// A few bytes that claim to be a picture of 60000 by 60000.
	bomb := encoded(t, "png", halves(2, 2))
	binary.BigEndian.PutUint32(bomb[16:], 60000)
	binary.BigEndian.PutUint32(bomb[20:], 60000)
	binary.BigEndian.PutUint32(bomb[29:], crc32.ChecksumIEEE(bomb[12:29]))
	photo := encoded(t, "jpeg", halves(1200, 600))
	for name, data := range map[string][]byte{
		"empty.png": nil, "words.png": []byte("not a picture"), "bomb.png": bomb, "cut.jpg": photo[:len(photo)/2],
		"header.jpg": photo[:2], "bad exif.jpg": append([]byte{0xff, 0xd8, 0xff, 0xe1, 0, 1}, photo[2:]...),
	} {
		if r, body := l.thumb(l.put(name, data)); r.StatusCode != 204 || len(body) != 0 {
			t.Errorf("%s: %d with %d bytes, want 204", name, r.StatusCode, len(body))
		}
	}
}

func TestThumbnailAccess(t *testing.T) {
	l := newLinking(t)
	first := l.put("a.png", encoded(t, "png", halves(500, 500)))
	r, before := l.thumb(first)
	tag := r.Header.Get("ETag")
	if r.StatusCode != 200 || !strings.HasPrefix(tag, `"t1-`) {
		t.Fatalf("%d %q", r.StatusCode, tag)
	}
	if r, body := l.thumb(first, "If-None-Match", tag); r.StatusCode != 304 || len(body) != 0 {
		t.Errorf("the same picture: %d", r.StatusCode)
	}
	base := l.url + "/v1/drives/test/thumbnails/" + first.ID
	owner := []string{"Authorization", "Bearer " + l.owner}
	for _, q := range []string{"", "?rev=0", "?rev=-1", "?rev=x"} {
		if r, _ := fetch(t, "GET", base+q, owner...); r.StatusCode != 400 {
			t.Errorf("%q: %d, want 400", q, r.StatusCode)
		}
	}
	if r, _ := fetch(t, "GET", fmt.Sprintf("%s?rev=%d", base, first.Rev)); r.StatusCode != 401 {
		t.Errorf("without a token: %d", r.StatusCode)
	}

	second := l.changeFiles(api.Op{Kind: api.OpPut, Path: "a.png", Base: first.Rev, Content: contentOf(t, l, encoded(t, "png", halves(500, 100)))})[0].Entry
	if r, now := l.thumb(second); r.StatusCode != 200 || bytes.Equal(now, before) || r.Header.Get("ETag") == tag {
		t.Errorf("a new revision: %d", r.StatusCode)
	}
	if r, old := l.thumb(first); r.StatusCode != 200 || !bytes.Equal(old, before) {
		t.Errorf("the earlier revision: %d", r.StatusCode)
	}
	// It is still in memory, and must not outlive access to the file.
	l.changeFiles(api.Op{Kind: api.OpDelete, ID: second.ID, Base: second.Rev})
	if r, _ := l.thumb(second, "If-None-Match", tag); r.StatusCode != 404 {
		t.Errorf("a deleted file: %d, want 404", r.StatusCode)
	}
}

func contentOf(t *testing.T, l *linking, data []byte) *api.Content {
	t.Helper()
	c, err := api.Upload(t.Context(), l.drive, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestThumbnailCacheIsBounded(t *testing.T) {
	c := newThumbnails()
	for i := range 40 {
		c.keep(&thumbnail{cid: fmt.Sprint(i), data: make([]byte, 1<<20)})
		c.kept("0") // in use, so it stays
	}
	if c.size > thumbCache || len(c.byCID) != c.order.Len() || c.kept("0") == nil || c.kept("1") != nil || c.kept("39") == nil {
		t.Errorf("%d bytes in %d", c.size, len(c.byCID))
	}
}

func TestDecodeCost(t *testing.T) {
	photo := encoded(t, "jpeg", halves(100, 100))
	if cost, _ := decodeCost(bytes.NewReader(photo)); cost != 40_000 {
		t.Errorf("baseline: %d", cost)
	}
	// The frame marker alone says that it is progressive.
	progressive := bytes.Replace(photo, []byte{0xff, 0xc0}, []byte{0xff, 0xc2}, 1)
	if cost, _ := decodeCost(bytes.NewReader(progressive)); cost != 200_000 {
		t.Errorf("progressive: %d", cost)
	}
}
