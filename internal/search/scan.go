package search

import (
	"bytes"
	"slices"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
)

// scan returns the matching lines after line skip, stopping when it has limit of them,
// and where each ends. It reports false when the content is not text.
func (p *pattern) scan(text []byte, skip, context, limit int, auto *dfa) (found []api.Match, ends []int, ok bool) {
	if !isText(text) {
		return nil, nil, false
	}
	// Match only the suffix, but keep the whole text for context before it.
	offset := afterLines(text, skip)
	lines := lineReader{text: text, counted: offset, lines: skip}
	found, ends = p.scanPart(&lines, offset, len(text), context, limit, auto)
	return found, ends, true
}

// scanPart is scan for the whole lines between two offsets in the text of lines.
func (p *pattern) scanPart(lines *lineReader, offset, stop, context, limit int, auto *dfa) (found []api.Match, ends []int) {
	p.eachCandidate(lines.text[offset:stop], auto, func(start, end, first int, line []byte) bool {
		if first < 0 {
			if len(line) > api.MaxLine {
				at := p.re.FindIndex(line)
				if at == nil {
					return true
				}
				first = at[0]
			} else if !p.re.Match(line) {
				return true
			}
		}
		start, end = start+offset, end+offset
		m := api.Match{Line: lines.number(start)}
		m.Text, m.Cut = api.CutLine(line, first)
		m.Before, m.After = lines.before(start, context), lines.after(end, context)
		found, ends = append(found, m), append(ends, end)
		return len(found) < limit
	})
	return found, ends
}

// afterLines locates a cursor in the current revision. Count newlines in
// blocks so even a sparse match near the end needs few individual searches.
func afterLines(text []byte, n int) int {
	const block = 4096
	at := 0
	for n > 0 && at+block <= len(text) {
		lines := bytes.Count(text[at:at+block], []byte{'\n'})
		if lines >= n {
			break
		}
		at += block
		n -= lines
	}
	for ; n > 0; n-- {
		next := bytes.IndexByte(text[at:], '\n')
		if next < 0 {
			return len(text)
		}
		at += next + 1
	}
	return at
}

// count adds up the matching lines by the text of the first group, or all of
// them under name when the pattern has none.
func (p *pattern) count(text []byte, name string, auto *dfa) (map[string]int, bool) {
	if !isText(text) {
		return nil, false
	}
	counts := map[string]int{}
	p.eachCandidate(text, auto, func(_, _, first int, line []byte) bool {
		of := name
		if p.re.NumSubexp() > 0 {
			// A proven literal has no anchors or boundary conditions.
			if first >= 0 {
				line = line[first:]
			}
			at := p.re.FindSubmatchIndex(line)
			if at == nil {
				return true
			}
			of = ""
			if at[2] >= 0 {
				of, _ = api.CutLine(line[at[2]:at[3]], 0)
			}
		} else if first < 0 && !p.re.Match(line) {
			return true
		}
		counts[of]++
		return true
	})
	return counts, true
}

// eachCandidate calls visit on possible matches until it returns false.
// For exact literals first is the byte offset of the first match within line.
// Otherwise it is -1 and the caller must check the regular expression.
// With no literal to look for, auto passes over lines; it may be nil.
func (p *pattern) eachCandidate(text []byte, auto *dfa, visit func(start, end, first int, line []byte) bool) {
	if len(text) == 0 {
		return // it has no lines
	}
	lines := lineReader{text: text}
	look := text
	var hints *finder
	if len(p.find.list) > 0 {
		if p.find.fold {
			look = lowerASCII(nil, text)
		}
		if !p.find.fold || !bytes.Contains(text, kelvin) && !bytes.Contains(text, longS) {
			hints = newFinder(p.find.list)
		}
	}
	for at := 0; at <= len(text); {
		if hints != nil {
			if at = hints.from(look, at); at < 0 {
				return
			}
		} else if auto != nil {
			if i, ok := auto.find(text, at); !ok {
				auto = nil
			} else if i < 0 {
				return
			} else {
				at = i
			}
		}
		if at > 0 && at == len(text) && text[at-1] == '\n' {
			return // a final newline does not start another line
		}
		start, end := lines.around(at)
		line := trimCR(text[start:end])
		first := -1
		if hints != nil && p.plain {
			first = at - start
		}
		at = end + 1
		if !visit(start, end, first, line) {
			return
		}
	}
}

func isText(data []byte) bool { return bytes.IndexByte(data, 0) < 0 && utf8.Valid(data) }

func trimCR(line []byte) []byte { return bytes.TrimSuffix(line, []byte("\r")) }

func shown(line []byte) string {
	text, _ := api.CutLine(trimCR(line), 0)
	return text
}

// lineReader finds lines in a text. Line numbers are counted on from the last one asked for.
type lineReader struct {
	text    []byte
	counted int
	lines   int
}

func (l *lineReader) around(at int) (start, end int) {
	// On a very long line, skip whole blocks without a newline before
	// searching backwards byte by byte.
	prefix := l.text[:at]
	const block = 1024
	for len(prefix) >= block && bytes.IndexByte(prefix[len(prefix)-block:], '\n') < 0 {
		prefix = prefix[:len(prefix)-block]
	}
	start = bytes.LastIndexByte(prefix, '\n') + 1
	if end = bytes.IndexByte(l.text[at:], '\n'); end < 0 {
		return start, len(l.text)
	}
	return start, at + end
}

func (l *lineReader) number(start int) int {
	l.lines += bytes.Count(l.text[l.counted:start], []byte("\n"))
	l.counted = start
	return l.lines + 1
}

func (l *lineReader) before(start, n int) []string {
	var lines []string
	for ; n > 0 && start > 0; n-- {
		from, end := l.around(start - 1)
		lines = append(lines, shown(l.text[from:end]))
		start = from
	}
	slices.Reverse(lines)
	return lines
}

func (l *lineReader) after(end, n int) []string {
	var lines []string
	for ; n > 0 && end+1 < len(l.text); n-- {
		from, to := l.around(end + 1)
		lines = append(lines, shown(l.text[from:to]))
		end = to
	}
	return lines
}
