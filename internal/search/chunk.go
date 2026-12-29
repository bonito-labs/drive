package search

import (
	"cmp"
	"hash/maphash"
	"slices"
	"sort"
	"strings"
)

// A listing is held in chunks of files in path order, so that a change copies
// the files of one chunk and the list of chunks, not every file. A chunk is
// never changed. Its strings share one allocation, which keeps a drive of a
// million files to about 160 bytes each with nothing for the collector to walk.
type chunk struct {
	text string // id, path and cid of each file in turn
	rows []row
	ids  []uint32 // a hash of each id, to find a file that a change names
}

type row struct {
	at, path  uint32
	id, cid   uint16
	rev, size int64
}

var idSeed = maphash.MakeSeed()

func idHash(id string) uint32 { return uint32(maphash.String(idSeed, id)) }

func newChunk(files []File) *chunk {
	n := 0
	for _, f := range files {
		n += len(f.ID) + len(f.Path) + len(f.CID)
	}
	var text strings.Builder
	text.Grow(n)
	c := &chunk{rows: make([]row, len(files)), ids: make([]uint32, len(files))}
	for i, f := range files {
		c.rows[i] = row{uint32(text.Len()), uint32(len(f.Path)), uint16(len(f.ID)), uint16(len(f.CID)), f.Rev, f.Size}
		c.ids[i] = idHash(f.ID)
		text.WriteString(f.ID)
		text.WriteString(f.Path)
		text.WriteString(f.CID)
	}
	c.text = text.String()
	return c
}

func (c *chunk) file(i int) File {
	r := &c.rows[i]
	id := int(r.at)
	path := id + int(r.id)
	cid := path + int(r.path)
	return File{Path: c.text[path:cid], ID: c.text[id:path], CID: c.text[cid : cid+int(r.cid)], Rev: r.rev, Size: r.size}
}

func (c *chunk) path(i int) string {
	r := &c.rows[i]
	path := int(r.at) + int(r.id)
	return c.text[path : path+int(r.path)]
}

// appendChunks appends files, which are in order, in chunks of up to size.
func appendChunks(chunks []*chunk, files []File, size int) []*chunk {
	n := (len(files) + size - 1) / size
	for i := range n {
		chunks = append(chunks, newChunk(files[i*len(files)/n:(i+1)*len(files)/n]))
	}
	return chunks
}

// seek returns the chunk and row of the first file whose path is from or sorts
// after it.
func seek(chunks []*chunk, from string) (int, int) {
	i := sort.Search(len(chunks), func(i int) bool { return chunks[i].path(len(chunks[i].rows)-1) >= from })
	if i == len(chunks) {
		return i, 0
	}
	c := chunks[i]
	return i, sort.Search(len(c.rows), func(j int) bool { return c.path(j) >= from })
}

func byPath(a, b File) int { return cmp.Compare(a.Path, b.Path) }

// edit returns the chunks without the files whose id is in drop and with those
// of add. Chunks that neither touches are shared with the old list.
func edit(chunks []*chunk, drop map[string]bool, add []File, size int) []*chunk {
	slices.SortStableFunc(add, byPath)
	// One bit for each low half of a hash rules out nearly every file at once.
	var wanted [1 << 10]uint64
	for id := range drop {
		h := idHash(id)
		wanted[h>>6&1023] |= 1 << (h & 63)
	}
	held := func(c *chunk) bool {
		for i, h := range c.ids {
			if wanted[h>>6&1023]&(1<<(h&63)) != 0 && drop[c.file(i).ID] {
				return true
			}
		}
		return false
	}
	next := make([]*chunk, 0, len(chunks)+1)
	for k, c := range chunks {
		// The files to add that sort before the next chunk belong to this one.
		n := len(add)
		if k+1 < len(chunks) {
			n, _ = slices.BinarySearchFunc(add, chunks[k+1].path(0), func(f File, path string) int { return cmp.Compare(f.Path, path) })
		}
		if n == 0 && !held(c) {
			next = appendChunk(next, c, size)
			continue
		}
		files := make([]File, 0, len(c.rows)+n)
		for i := range c.rows {
			if f := c.file(i); !drop[f.ID] {
				files = append(files, f)
			}
		}
		files = append(files, add[:n]...)
		add = add[n:]
		slices.SortStableFunc(files, byPath)
		for _, c := range appendChunks(nil, files, size) {
			next = appendChunk(next, c, size)
		}
	}
	return appendChunks(next, add, size)
}

// appendChunk joins c to the last chunk when both are small, so that deletes do
// not leave a long list of nearly empty chunks.
func appendChunk(chunks []*chunk, c *chunk, size int) []*chunk {
	if n := len(chunks); n > 0 && len(chunks[n-1].rows)+len(c.rows) <= size/2 {
		last := chunks[n-1]
		files := make([]File, 0, len(last.rows)+len(c.rows))
		for _, one := range []*chunk{last, c} {
			for i := range one.rows {
				files = append(files, one.file(i))
			}
		}
		chunks[n-1] = newChunk(files)
		return chunks
	}
	return append(chunks, c)
}

// under returns the files that a change to the folder or file at path covers.
func under(chunks []*chunk, path string) []File {
	var files []File
	k, i := seek(chunks, path)
	// Everything in the folder, and names such as path+".x", sort before path+"0".
	for ; k < len(chunks); k, i = k+1, 0 {
		for c := chunks[k]; i < len(c.rows); i++ {
			p := c.path(i)
			if p >= path+"0" {
				return files
			}
			if p == path || strings.HasPrefix(p, path+"/") {
				files = append(files, c.file(i))
			}
		}
	}
	return files
}
