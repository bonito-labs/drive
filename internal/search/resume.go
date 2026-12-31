package search

import (
	"bytes"
	"context"

	"github.com/bonito-labs/drive/internal/api"
)

// blockSource is a Source that can read a part of a file.
type blockSource interface {
	// ReadBlocks appends the blocks of the file from first up to last to buf.
	ReadBlocks(ctx context.Context, f File, first, last int64, buf []byte) ([]byte, error)
}

// resume finds what follows j.at and reads only the blocks that takes. An
// earlier page saw that all of the content is text. It reports false when the
// offset does not fit the content, which must then be read from the start.
func (j *job) resume(ctx context.Context, src blockSource, p *pattern, auto *dfa, context, limit int, buf []byte) ([]byte, bool) {
	size := j.file.Size
	if j.at >= size {
		j.text = j.at == size
		return buf, j.text
	}
	blocks := api.BlockCount(size)
	first := (j.at - 1) / api.BlockSize
	last := first + 1
	text, err := src.ReadBlocks(ctx, j.file, first, last, buf[:0])
	at := int(j.at - first*api.BlockSize)
	for err == nil && first > 0 && len(text) >= at && backLines(text[:at], context) < 0 {
		start := max(0, 2*first-last)
		text, err = src.ReadBlocks(ctx, j.file, start, last, text[:0])
		at += int((first - start) * api.BlockSize)
		first = start
	}
	if err == nil && (len(text) < at || text[at-1] != '\n') {
		return text[:0], false
	}

	j.base = first * api.BlockSize
	lines := lineReader{counted: at, lines: j.skip}
	for err == nil {
		lines.text = text
		stop := len(text)
		if last < blocks {
			// The lines after a match must be here too.
			stop = backLines(text, context)
		}
		if stop > at {
			found, ends := p.scanPart(&lines, at, stop, context, limit-len(j.found), auto)
			j.found, j.ends, at = append(j.found, found...), append(j.ends, ends...), stop
		}
		if last == blocks || len(j.found) == limit {
			break
		}
		// Twice as much each time, as a line may be longer than any one part.
		more := min(blocks, 2*last-first)
		text, err = src.ReadBlocks(ctx, j.file, last, more, text)
		last = more
	}
	j.text = err == nil
	if err != nil {
		j.found, j.ends = nil, nil
		if api.CodeOf(err) != api.CodeNotFound {
			j.err = err
		}
	}
	if cap(text) > 1<<20 {
		return nil, true
	}
	return text[:0], true
}

// backLines returns where the last n whole lines of text start, or -1 when it
// does not hold the start of the first of them.
func backLines(text []byte, n int) int {
	at := len(text)
	for ; n >= 0; n-- {
		if at = bytes.LastIndexByte(text[:at], '\n'); at < 0 {
			return -1
		}
	}
	return at + 1
}
