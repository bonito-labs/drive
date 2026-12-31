package sharedlog

import (
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"math/bits"
	"slices"
	"time"
)

// Rounds and snapshots begin with "BNT", a letter for the kind, the version and
// the SHA-256 of all the rest. Every later version must keep that, so that this
// one can tell newer data from damaged data.
const (
	version   = 1
	sealSize  = 5 + sha256.Size
	kindRound = 'R'
	kindSnap  = 'S'

	maxText    = 256
	maxObject  = 16 << 20       // no object that is read whole is larger
	maxRaw     = 8 << 20        // pages in one object, before compression
	maxPacked  = maxRaw + 1<<20 // with their numbers
	chunkSize  = 1 << 20        // of a snapshot
	alignPages = 1024           // where a large round is cut
)

var maxRound = MaxRound // less in tests

func damaged(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrDamaged, fmt.Sprintf(format, args...))
}

func seal(kind byte, body []byte) []byte {
	data := slices.Concat([]byte{'B', 'N', 'T', kind, version}, make([]byte, sha256.Size), body)
	sum := sealSum(data)
	copy(data[5:], sum[:])
	return data
}

func sealSum(data []byte) (out [sha256.Size]byte) {
	sum := sha256.New()
	sum.Write(data[:5])
	sum.Write(data[sealSize:])
	sum.Sum(out[:0])
	return out
}

func unseal(kind byte, data []byte) ([]byte, error) {
	if len(data) < sealSize || string(data[:3]) != "BNT" || data[3] != kind {
		return nil, damaged("it is not in the format of Bonito")
	}
	if sealSum(data) != [sha256.Size]byte(data[5:sealSize]) {
		return nil, damaged("the checksum is wrong")
	}
	if data[4] > version {
		return nil, ErrNewer
	}
	if data[4] != version {
		return nil, damaged("version %d is unknown", data[4])
	}
	return data[sealSize:], nil
}

func deflate(raw []byte) []byte {
	var out bytes.Buffer
	w, _ := flate.NewWriter(&out, flate.DefaultCompression)
	w.Write(raw)
	w.Close()
	return out.Bytes()
}

// inflate never makes more than limit bytes, whatever data says.
func inflate(data []byte, limit int) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(flate.NewReader(bytes.NewReader(data)), int64(limit)+1))
	if err != nil {
		return nil, damaged("%v", err)
	}
	if len(raw) > limit {
		return nil, damaged("it is too large")
	}
	return raw, nil
}

// input takes values off the front of b. After the first bad one bad is set and
// all others are zero.
type input struct {
	b   []byte
	bad bool
}

func (in *input) number(limit uint64) uint64 {
	v, n := binary.Uvarint(in.b)
	if in.bad || n <= 0 || v > limit {
		in.bad = true
		return 0
	}
	in.b = in.b[n:]
	return v
}

func (in *input) signed() int64 {
	v, n := binary.Varint(in.b)
	if in.bad || n <= 0 {
		in.bad = true
		return 0
	}
	in.b = in.b[n:]
	return v
}

func (in *input) take(n int) []byte {
	if in.bad || n > len(in.b) {
		in.bad = true
		return nil
	}
	out := in.b[:n:n]
	in.b = in.b[n:]
	return out
}

func (in *input) text() string { return string(in.take(int(in.number(maxText)))) }

func (in *input) time() time.Time {
	sec := in.signed()
	return time.Unix(sec, int64(in.number(999_999_999))).UTC()
}

func (in *input) pageSize() int {
	size := int(in.number(65536))
	in.bad = in.bad || !goodPageSize(size)
	return size
}

func goodPageSize(n int) bool { return n >= 512 && n <= 65536 && bits.OnesCount(uint(n)) == 1 }

func addText(b []byte, s string) []byte {
	return append(binary.AppendUvarint(b, uint64(len(s))), s...)
}

func addTime(b []byte, t time.Time) []byte {
	return binary.AppendUvarint(binary.AppendVarint(b, t.Unix()), uint64(t.Nanosecond()))
}

// part is an object that holds pages of a large round. Round base was the next
// one when it was uploaded.
type part struct {
	base int64
	sum  [sha256.Size]byte
}

func (p part) name() string { return partDir(p.base) + "/" + hex.EncodeToString(p.sum[:]) }

// head is the object log/<seq>: a round with its pages, or with the names of
// the parts that hold them.
type head struct {
	Round
	id     string // of the shared data
	parts  []part
	packed []byte
}

func (h head) encode() []byte {
	b := addText(nil, h.id)
	b = binary.AppendUvarint(b, uint64(h.Seq))
	b = addText(b, h.Writer)
	b = addText(b, h.Nonce)
	b = binary.AppendUvarint(b, uint64(h.Schema))
	b = addTime(b, h.Time)
	b = binary.AppendUvarint(b, uint64(h.PageSize))
	b = binary.AppendUvarint(b, uint64(h.Pages))
	b = binary.AppendUvarint(b, uint64(len(h.parts)))
	for _, p := range h.parts {
		b = binary.AppendUvarint(b, uint64(h.Seq-p.base))
		b = append(b, p.sum[:]...)
	}
	return seal(kindRound, append(b, h.packed...))
}

func decodeHead(data []byte) (h head, err error) {
	b, err := unseal(kindRound, data)
	if err != nil {
		return head{}, err
	}
	in := &input{b: b}
	h.id = in.text()
	h.Seq = int64(in.number(math.MaxInt64))
	h.Writer = in.text()
	h.Nonce = in.text()
	h.Schema = int(in.number(math.MaxInt32))
	h.Time = in.time()
	h.PageSize = in.pageSize()
	h.Pages = uint32(in.number(math.MaxUint32))
	sums := map[[sha256.Size]byte]bool{}
	for range in.number(uint64(len(in.b) / (sha256.Size + 1))) {
		p := part{base: h.Seq - int64(in.number(reach))}
		copy(p.sum[:], in.take(sha256.Size))
		h.parts = append(h.parts, p)
		// No two parts hold the same pages. One that is named again and again
		// would fill the memory.
		in.bad = in.bad || p.base < 1 || sums[p.sum]
		sums[p.sum] = true
	}
	h.packed = in.b
	if in.bad || h.Seq < 1 || len(h.parts) > 0 && len(h.packed) > 0 {
		return head{}, damaged("a round cannot be read")
	}
	return h, nil
}

// pack writes how many pages there are, the distances between their numbers and
// then their data.
func pack(pages []Page) []byte {
	b := binary.AppendUvarint(nil, uint64(len(pages)))
	last := uint32(0)
	for _, p := range pages {
		b = binary.AppendUvarint(b, uint64(p.No-last))
		last = p.No
	}
	if len(pages) > 0 {
		b = slices.Grow(b, len(pages)*len(pages[0].Data))
	}
	for _, p := range pages {
		b = append(b, p.Data...)
	}
	return deflate(b)
}

func unpack(data []byte, pageSize int, limit uint32) ([]Page, error) {
	raw, err := inflate(data, maxPacked)
	if err != nil {
		return nil, err
	}
	in := &input{b: raw}
	pages := make([]Page, in.number(uint64(len(raw)/pageSize)))
	last := uint64(0)
	for i := range pages {
		step := in.number(math.MaxUint32)
		last += step
		if in.bad || step == 0 || last > uint64(limit) {
			return nil, damaged("a page has an impossible number")
		}
		pages[i].No = uint32(last)
	}
	if in.bad || len(in.b) != len(pages)*pageSize {
		return nil, damaged("pages are missing")
	}
	for i := range pages {
		pages[i].Data = in.take(pageSize)
	}
	return pages, nil
}

// split cuts the pages of a large round. It prefers to cut at fixed page
// numbers: when the same work runs again after another computer was first, most
// parts come out the same and are not uploaded again.
func split(pages []Page, pageSize int) [][]Page {
	if len(pages)*pageSize <= maxRaw {
		return [][]Page{pages}
	}
	var out [][]Page
	start := 0
	for i := 1; i < len(pages); i++ {
		size := (i - start) * pageSize
		if size+pageSize > maxRaw || size >= maxRaw/2 && pages[i].No/alignPages != pages[i-1].No/alignPages {
			out = append(out, pages[start:i])
			start = i
		}
	}
	return append(out, pages[start:])
}

// chunk names a piece of a snapshot: the hash of what is in it and a random
// number of the upload. So a name never comes back after it was deleted.
type chunk [sha256.Size + 8]byte

func (c chunk) name() string { return chunkDir + hex.EncodeToString(c[:]) }

func (c chunk) sum() [sha256.Size]byte { return [sha256.Size]byte(c[:sha256.Size]) }

type manifest struct {
	Snapshot
	id     string
	chunks []chunk
}

func (s Snapshot) size() int64 { return int64(s.PageSize) * int64(s.Pages) }

func (m manifest) encode() []byte {
	b := addText(nil, m.id)
	b = binary.AppendUvarint(b, uint64(m.Seq))
	b = binary.AppendUvarint(b, uint64(m.Schema))
	b = addTime(b, m.Time)
	b = binary.AppendUvarint(b, uint64(m.PageSize))
	b = binary.AppendUvarint(b, uint64(m.Pages))
	for _, c := range m.chunks {
		b = append(b, c[:]...)
	}
	return seal(kindSnap, b)
}

func decodeManifest(data []byte) (m manifest, err error) {
	b, err := unseal(kindSnap, data)
	if err != nil {
		return manifest{}, err
	}
	in := &input{b: b}
	m.id = in.text()
	m.Seq = int64(in.number(math.MaxInt64))
	m.Schema = int(in.number(math.MaxInt32))
	m.Time = in.time()
	m.PageSize = in.pageSize()
	m.Pages = uint32(in.number(math.MaxUint32))
	n := (m.size() + chunkSize - 1) / chunkSize
	if in.bad || m.Seq < 1 || m.Pages == 0 || int64(len(in.b)) != n*int64(len(chunk{})) {
		return manifest{}, damaged("the list of a snapshot cannot be read")
	}
	for range n {
		m.chunks = append(m.chunks, chunk(in.take(len(chunk{}))))
	}
	return m, nil
}
