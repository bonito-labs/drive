package search

// What a file holds for a search of words, and the text of documents, which is
// expensive to take out and so is kept beside the index.

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/hex"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/doctext"
)

// The state of the content of a document in a segment.
const (
	stateText   = 1 << iota // Grep searches it
	stateWords              // it has words
	stateUnread             // its text could not be had
)

// keyFor is the content id as the index knows it. A document is read by what
// its name says it is, so the same bytes under another kind of name are kept apart.
func keyFor(cid [32]byte, name string) [32]byte {
	if kind := doctext.Format(name); kind != "" {
		cid[15] ^= kind[0] // d, p or x
		cid[14] ^= kind[len(kind)-1]
	}
	return cid
}

// wordsIn returns the text whose words a search finds, and the state of the content.
func wordsIn(name string, data []byte) (text []byte, places []doctext.Place, state byte) {
	if isText(data) {
		state = stateText
	}
	if doctext.Format(name) == "" {
		if state == stateText {
			return data, nil, state | stateWords
		}
		if otherText(data) {
			state |= stateUnread
		}
		return nil, nil, state
	}
	doc, err := doctext.Text(name, data)
	if err != nil {
		return nil, nil, state | stateUnread
	}
	return []byte(doc.Text), doc.Places, state | stateWords
}

// Copies share an index entry. Decide from the bytes alone here and let the
// search decide whether to count each copy as unread by its current name.
func otherText(data []byte) bool {
	return bytes.HasPrefix(data, []byte{0xFF, 0xFE}) || bytes.HasPrefix(data, []byte{0xFE, 0xFF}) || !bytes.ContainsFunc(data, func(r rune) bool { return r < ' ' && r != '\t' && r != '\n' && r != '\r' && r != '\f' })
}

// noText lists formats where a reader would not expect searchable text.
var noText = map[string]bool{}

func init() {
	for _, ext := range strings.Fields("jpg jpeg png gif webp heic tif tiff bmp psd raw dng mp3 wav aac m4a flac ogg mp4 mov m4v avi mkv webm zip gz tgz bz2 xz zst 7z rar tar dmg iso img bin exe dll so dylib o a class jar wasm db sqlite parquet") {
		noText["."+ext] = true
	}
}

func (x *Index) textFile(k key) string {
	return filepath.Join(x.dir, "text-"+hex.EncodeToString(k[:])+".gz")
}

// keepText stores the text of a document. Losing it only costs time, so
// nothing is synced and a failure is only noted.
func (x *Index) keepText(k key, text []byte, places []doctext.Place) {
	name := x.textFile(k)
	file, err := os.OpenFile(name+".tmp", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		x.fail(err)
		return
	}
	z, _ := gzip.NewWriterLevel(file, gzip.BestSpeed)
	head := binary.AppendUvarint(nil, uint64(len(places)))
	at := 0
	for _, p := range places {
		head = binary.AppendUvarint(head, uint64(p.At-at))
		head = binary.AppendUvarint(head, uint64(len(p.Name)))
		head = append(head, p.Name...)
		at = p.At
	}
	z.Write(head) // the first error stays until Close
	z.Write(text)
	err = z.Close()
	if closed := file.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = os.Rename(name+".tmp", name)
	}
	if err != nil {
		os.Remove(name + ".tmp")
		x.fail(err)
	}
}

// keptText reads what keepText stored. It reports false if that is not there or
// not whole.
func (x *Index) keptText(k key) (text []byte, places []doctext.Place, ok bool) {
	if x == nil {
		return nil, nil, false
	}
	file, err := os.Open(x.textFile(k))
	if err != nil {
		return nil, nil, false
	}
	defer file.Close()
	z, err := gzip.NewReader(file)
	if err != nil {
		return nil, nil, false
	}
	in := bufio.NewReader(z)
	number := func() (int, bool) {
		n, err := binary.ReadUvarint(in)
		return int(n), err == nil && n <= 1<<26
	}
	count, good := number()
	at := 0
	for range count {
		step, ok1 := number()
		n, ok2 := number()
		if !good || !ok1 || !ok2 || n > 1<<12 {
			return nil, nil, false
		}
		name := make([]byte, n)
		if _, err := io.ReadFull(in, name); err != nil {
			return nil, nil, false
		}
		at += step
		places = append(places, doctext.Place{At: at, Name: string(name)})
	}
	// Reading to the end checks the sum.
	text, err = io.ReadAll(in)
	return text, places, good && err == nil
}

// dropText removes the kept text of what no segment holds any more.
func (x *Index) dropText(keys []key) {
	st := x.cur.Load()
	for _, k := range keys {
		if _, _, ok := st.find(k); !ok {
			os.Remove(x.textFile(k))
		}
	}
}

// sweepText removes kept text that no segment of an index just opened holds.
func (x *Index) sweepText(entries []os.DirEntry) {
	st := x.cur.Load()
	for _, e := range entries {
		name, ours := strings.CutPrefix(e.Name(), "text-")
		if !ours || e.IsDir() {
			continue
		}
		b, err := hex.DecodeString(strings.TrimSuffix(name, ".gz"))
		if err == nil && len(b) == len(key{}) && strings.HasSuffix(name, ".gz") {
			if _, _, ok := st.find(key(b)); ok {
				continue
			}
		}
		if slices.Contains([]string{".gz", ".tmp"}, path.Ext(name)) {
			os.Remove(filepath.Join(x.dir, e.Name()))
		}
	}
}
