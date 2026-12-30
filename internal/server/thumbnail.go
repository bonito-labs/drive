package server

import (
	"bufio"
	"bytes"
	"container/list"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	_ "image/gif" // decoded here
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

const (
	thumbSide   = 320       // pixels of the longest side
	thumbSource = 64 << 20  // bytes of the largest picture read
	thumbMemory = 256 << 20 // bytes that all pictures being decoded may take
	thumbCache  = 32 << 20  // bytes of finished thumbnails kept
	// thumbVersion changes when the same picture would give another thumbnail.
	thumbVersion = "t1-"
)

// thumbnails makes small copies of pictures and keeps the recent ones. The
// contents name them, so no one gets one without access to the picture itself.
type thumbnails struct {
	memory *semaphore.Weighted

	mu    sync.Mutex
	order *list.List // of *thumbnail, the last used first
	byCID map[string]*list.Element
	size  int
}

// thumbnail has no data for a picture that cannot be shown small.
type thumbnail struct {
	cid, kind string
	data      []byte
}

func newThumbnails() *thumbnails {
	return &thumbnails{memory: semaphore.NewWeighted(thumbMemory), order: list.New(), byCID: map[string]*list.Element{}}
}

// get answers with a small JPEG or PNG, or with nothing when there is none to
// make, which a browser takes for a picture that failed to load.
func (t *thumbnails) get(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	q := readQuery(r)
	rev := q.number("rev", 0)
	if q.err != nil {
		return q.err
	}
	if rev <= 0 {
		return api.Errorf(api.CodeInvalid, "Give a positive revision.")
	}
	// Someone who can no longer see the file now gets no old revision of it.
	e, err := d.StatID(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	m, err := d.Manifest(r.Context(), e.ID, rev)
	if err != nil {
		return err
	}
	h := w.Header()
	h.Set("Cache-Control", "private, no-cache")
	tag := `"` + thumbVersion + m.Entry.CID + `"`
	h.Set("ETag", tag)
	if r.Header.Get("If-None-Match") == tag {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	made, err := t.of(r.Context(), d, m)
	if err != nil {
		h.Del("ETag")
		return err
	}
	if made.data == nil {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	h.Set("Content-Type", made.kind)
	h.Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(made.data))
	return nil
}

func (t *thumbnails) of(ctx context.Context, d api.Drive, m api.Manifest) (*thumbnail, error) {
	if m.Entry.Size == 0 || m.Entry.Size > thumbSource {
		return &thumbnail{}, nil
	}
	if made := t.kept(m.Entry.CID); made != nil {
		return made, nil
	}
	source := &sourceError{Reader: client.NewReader(ctx, d, m)}
	defer source.Close()
	need, turn := decodeCost(source)
	if source.err != nil {
		return nil, source.err
	}
	made := &thumbnail{cid: m.Entry.CID}
	if need > 0 && need <= thumbMemory {
		if err := t.memory.Acquire(ctx, need); err != nil {
			return nil, err
		}
		defer t.memory.Release(need)
		// Another request may have made it while this one waited.
		if made := t.kept(m.Entry.CID); made != nil {
			return made, nil
		}
		if _, err := source.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		picture, _, err := image.Decode(bufio.NewReaderSize(source, 64<<10))
		if source.err != nil {
			return nil, source.err
		}
		if err == nil {
			made.data, made.kind = shrink(picture, turn)
		}
	}
	t.keep(made)
	return made, nil
}

func (t *thumbnails) kept(cid string) *thumbnail {
	t.mu.Lock()
	defer t.mu.Unlock()
	at := t.byCID[cid]
	if at == nil {
		return nil
	}
	t.order.MoveToFront(at)
	return at.Value.(*thumbnail)
}

func (t *thumbnails) keep(made *thumbnail) {
	const overhead = 256 // so that many empty ones do not grow without end
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.byCID[made.cid] != nil {
		return
	}
	t.byCID[made.cid] = t.order.PushFront(made)
	t.size += len(made.data) + overhead
	for t.size > thumbCache {
		old := t.order.Remove(t.order.Back()).(*thumbnail)
		delete(t.byCID, old.cid)
		t.size -= len(old.data) + overhead
	}
}

// sourceError tells a picture that is broken from one that could not be read.
type sourceError struct {
	*client.Reader
	err error
}

func (s *sourceError) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	if err != nil && err != io.EOF {
		s.err = err
	}
	return n, err
}

// decodeCost returns about how much memory decoding takes, from the header
// alone, and the EXIF orientation. The cost of what cannot be decoded is 0.
func decodeCost(from io.ReadSeeker) (cost int64, turn int) {
	config, kind, err := image.DecodeConfig(bufio.NewReader(from))
	if err != nil || config.Width <= 0 || config.Height <= 0 {
		return 0, 1
	}
	each, turn := int64(4), 1
	switch kind {
	case "jpeg":
		if _, err := from.Seek(0, io.SeekStart); err != nil {
			return 0, 1
		}
		var progressive bool
		// A progressive JPEG keeps every coefficient until the end.
		if progressive, turn = jpegHeader(bufio.NewReader(from)); progressive {
			each = 20
		}
	case "png":
		if config.ColorModel == color.RGBA64Model || config.ColorModel == color.NRGBA64Model {
			each = 8
		}
		each *= 2 // the passes of an interlaced one
	}
	if int64(config.Width) > thumbMemory/int64(config.Height) {
		return 0, 1
	}
	return int64(config.Width) * int64(config.Height) * each, turn
}

// jpegHeader reads the segments up to the frame.
func jpegHeader(r *bufio.Reader) (progressive bool, turn int) {
	turn = 1
	if _, err := r.Discard(2); err != nil {
		return false, turn
	}
	for {
		var head [4]byte
		if b, err := r.ReadByte(); err != nil || b != 0xff {
			return true, turn // unusual, so count it as the costly kind
		}
		for {
			b, err := r.ReadByte()
			if err != nil {
				return true, turn
			}
			if b != 0xff {
				head[1] = b
				break
			}
		}
		if _, err := io.ReadFull(r, head[2:]); err != nil {
			return true, turn
		}
		marker, size := head[1], int(binary.BigEndian.Uint16(head[2:]))-2
		if size < 0 {
			return true, turn
		}
		switch {
		case marker == 0xc0 || marker == 0xc1:
			return false, turn
		case marker == 0xc2 || marker == 0xda:
			return true, turn
		case marker == 0xe1:
			data := make([]byte, size)
			if _, err := io.ReadFull(r, data); err != nil {
				return true, turn
			}
			if found := orientation(data); found != 0 {
				turn = found
			}
		default:
			if _, err := r.Discard(size); err != nil {
				return true, turn
			}
		}
	}
}

// orientation finds how a camera was held, 1 to 8, or 0 when EXIF does not say.
func orientation(exif []byte) int {
	tiff, ok := bytes.CutPrefix(exif, []byte("Exif\x00\x00"))
	if !ok || len(tiff) < 8 {
		return 0
	}
	var order binary.ByteOrder = binary.BigEndian
	if tiff[0] == 'I' {
		order = binary.LittleEndian
	}
	at := int64(order.Uint32(tiff[4:]))
	if at+2 > int64(len(tiff)) {
		return 0
	}
	fields := tiff[at+2:]
	for range order.Uint16(tiff[at:]) {
		if len(fields) < 12 {
			return 0
		}
		if order.Uint16(fields) == 0x0112 {
			if turn := int(order.Uint16(fields[8:])); turn >= 1 && turn <= 8 {
				return turn
			}
			return 0
		}
		fields = fields[12:]
	}
	return 0
}

// shrink draws the picture upright, at most thumbSide long, and encodes it.
func shrink(from image.Image, turn int) (data []byte, kind string) {
	b := from.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, ""
	}
	tw, th := w, h
	if long := max(w, h); long > thumbSide {
		tw, th = max(1, w*thumbSide/long), max(1, h*thumbSide/long)
	}
	size := image.Rect(0, 0, tw, th)
	if turn >= 5 {
		size = image.Rect(0, 0, th, tw)
	}
	to := image.NewRGBA(size)
	opaque := true
	for y := range th {
		for x := range tw {
			c := average(from, b.Min.X+x*w/tw, b.Min.Y+y*h/th, b.Min.X+(x+1)*w/tw, b.Min.Y+(y+1)*h/th)
			opaque = opaque && c.A == 0xff
			tx, ty := upright(x, y, tw, th, turn)
			to.SetRGBA(tx, ty, c)
		}
	}
	var out bytes.Buffer
	var err error
	if opaque {
		kind, err = "image/jpeg", jpeg.Encode(&out, to, &jpeg.Options{Quality: 82})
	} else {
		kind, err = "image/png", png.Encode(&out, to)
	}
	if err != nil {
		return nil, ""
	}
	return out.Bytes(), kind
}

// average mixes up to 4 by 4 points spread over a part of the picture. All
// points of a large photo would take seconds and look the same.
func average(from image.Image, x0, y0, x1, y1 int) color.RGBA {
	nx, ny := min(4, max(1, x1-x0)), min(4, max(1, y1-y0))
	var r, g, b, a uint32
	for i := range ny {
		for j := range nx {
			pr, pg, pb, pa := from.At(x0+(2*j+1)*(x1-x0)/(2*nx), y0+(2*i+1)*(y1-y0)/(2*ny)).RGBA()
			r, g, b, a = r+pr, g+pg, b+pb, a+pa
		}
	}
	n := uint32(nx * ny)
	return color.RGBA{R: uint8(r / n >> 8), G: uint8(g / n >> 8), B: uint8(b / n >> 8), A: uint8(a / n >> 8)}
}

// upright maps a point of a stored w by h picture to where EXIF wants it shown.
func upright(x, y, w, h, turn int) (int, int) {
	switch turn {
	case 2:
		return w - 1 - x, y
	case 3:
		return w - 1 - x, h - 1 - y
	case 4:
		return x, h - 1 - y
	case 5:
		return y, x
	case 6:
		return h - 1 - y, x
	case 7:
		return h - 1 - y, w - 1 - x
	case 8:
		return y, w - 1 - x
	}
	return x, y
}
