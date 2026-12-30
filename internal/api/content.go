package api

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"unicode/utf8"
)

// HashBlock names a block by its bytes.
func HashBlock(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ValidHash reports whether s is a lowercase hex SHA-256.
func ValidHash(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	for _, c := range []byte(s) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// ContentID names whole content from its size and blocks. For one block that is
// the name of the block.
func ContentID(size int64, blocks []string) string {
	if len(blocks) == 1 {
		return blocks[0]
	}
	h := sha256.New()
	h.Write([]byte("bonito-content-1\n"))
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(size)))
	for _, block := range blocks {
		h.Write([]byte(block))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// BlockCount is how many blocks content of a size has.
func BlockCount(size int64) int64 {
	return (size + BlockSize - 1) / BlockSize
}

// BlockLen is the length of block i of content of a size.
func BlockLen(size, i int64) int64 {
	return min(BlockSize, size-i*BlockSize)
}

// CutLine returns the part of a line that a search shows for a match at a byte
// offset, and whether that is less than the whole line.
func CutLine[T ~string | ~[]byte](line T, at int) (string, bool) {
	if len(line) <= MaxLine {
		return string(line), false
	}
	start := min(max(0, at-MaxLine/4), len(line)-MaxLine)
	end := start + MaxLine
	for start < end && !utf8.RuneStart(line[start]) {
		start++
	}
	for end > start && end < len(line) && !utf8.RuneStart(line[end]) {
		end--
	}
	return string(line[start:end]), true
}
