// Package textedit replaces exact pieces of text in a file.
package textedit

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Edit replaces Old with New. Old must occur once, counting overlapping
// matches, unless All is set. All replaces non-overlapping matches from left to right.
type Edit struct {
	Old, New string
	All      bool
}

// NotFoundError says which edit had no match and, if it can tell, why.
type NotFoundError struct {
	Index int
	Hint  string
}

func (e *NotFoundError) Error() string {
	return strings.TrimSpace("The old text was not found. " + e.Hint)
}

// AmbiguousError says which edit matched more than once, and where.
type AmbiguousError struct {
	Index, Count int
	Lines        []int // where the first matches start, from 1
	overlap      bool
}

func (e *AmbiguousError) Error() string {
	lines := make([]string, len(e.Lines))
	for i, n := range e.Lines {
		lines[i] = strconv.Itoa(n)
	}
	more := ""
	if e.Count > len(e.Lines) {
		more = " and more"
	}
	advice := "Include more of the text around it, or replace all of them."
	if e.overlap {
		advice = "Some matches overlap. Include more of the text around the one you mean."
	}
	return fmt.Sprintf("The old text occurs %d times (lines %s%s). %s",
		e.Count, strings.Join(lines, ", "), more, advice)
}

const maxLines = 20

var errSameText = errors.New("The old and new text are the same.")

// Apply makes the edits in order, each on the result of the one before. All of
// them succeed or the text is not changed.
func Apply(text string, edits []Edit) (string, error) {
	for i, e := range edits {
		switch {
		case e.Old == e.New:
			return "", errSameText
		case e.Old == "":
			if text != "" {
				return "", errors.New("The old text is empty. Give the text to replace.")
			}
			text = e.New
			continue
		}
		old, replacement := e.Old, e.New
		// Match the whole CRLF even when only the replacement spells it out.
		// Otherwise a leading LF matches halfway through a line ending.
		if usesCRLF(text) && !strings.Contains(old, "\r") {
			old = crlf(old)
			if !strings.Contains(replacement, "\r") {
				replacement = crlf(replacement)
			}
		}
		at := strings.Index(text, old)
		if at < 0 {
			old, replacement = crlf(old), crlf(replacement)
			at = strings.Index(text, old)
		}
		if at < 0 {
			return "", &NotFoundError{Index: i, Hint: hint(text, e.Old)}
		}
		if old == replacement {
			return "", errSameText
		}
		if e.All {
			text = strings.ReplaceAll(text, old, replacement)
			continue
		}
		// The next match can start inside this one, even on its last newline.
		if next := strings.Index(text[at+1:], old); next >= 0 {
			return "", ambiguity(text, old, i, at, at+1+next)
		}
		text = text[:at] + replacement + text[at+len(old):]
	}
	return text, nil
}

func usesCRLF(text string) bool {
	n := strings.Count(text, "\n")
	return n > 0 && strings.Count(text, "\r\n") == n
}

func crlf(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
}

// ambiguity counts all matches starting with the first two known positions.
func ambiguity(text, old string, index, prev, at int) *AmbiguousError {
	line := 1 + strings.Count(text[:prev], "\n")
	err := &AmbiguousError{Index: index, Count: 1, Lines: []int{line}}
	for {
		err.Count++
		if len(err.Lines) < maxLines {
			line += strings.Count(text[prev:at], "\n")
			err.Lines = append(err.Lines, line)
		}
		// Single bytes cannot overlap. After the last line we report,
		// count the remaining bytes in bulk.
		if len(old) == 1 && len(err.Lines) == maxLines {
			err.Count += strings.Count(text[at+1:], old)
			return err
		}
		step := at - prev
		if step < len(old) {
			err.overlap = true
		}
		prev = at

		// If the matches share at least half their bytes, step is the
		// shortest period of old: a shorter one would have given a match
		// between these two. On a run, check only the new bytes.
		if step <= len(old)/2 && strings.HasPrefix(text[at+len(old):], old[len(old)-step:]) {
			at += step
			continue
		}
		next := strings.Index(text[at+1:], old)
		if next < 0 {
			return err
		}
		at += 1 + next
	}
}

func hint(text, old string) string {
	line := closest(text, old)
	switch {
	case differsOnlyInSpace(text, old):
		// closest checks only the first nonblank line, which can start a different block.
		if line > 0 && !strings.Contains(strings.TrimSpace(old), "\n") {
			return fmt.Sprintf("It differs only in spaces or line endings, at line %d. Copy it exactly.", line)
		}
		return "It differs only in spaces or line endings. Copy it exactly."
	case line > 0:
		return fmt.Sprintf("The closest line is %d. Read the file again and copy the text exactly.", line)
	}
	return "Read the file again and copy the text exactly."
}

// Keep boundaries requested by old: "1400\n" cannot match "14000".
// A file edge also counts as a boundary, even without a final newline.
func differsOnlyInSpace(text, old string) bool {
	fields := strings.Fields(old)
	if len(fields) == 0 {
		return false
	}
	needle := strings.Join(fields, " ")
	if !strings.HasPrefix(old, fields[0]) {
		needle = " " + needle
	}
	if !strings.HasSuffix(old, fields[len(fields)-1]) {
		needle += " "
	}
	return strings.Contains(" "+squeeze(text)+" ", needle)
}

func squeeze(s string) string { return strings.Join(strings.Fields(s), " ") }

// closest is the line that equals the first non-blank line of old, spaces
// aside, or 0.
func closest(text, old string) int {
	first := ""
	for line := range strings.SplitSeq(old, "\n") {
		if first = squeeze(line); first != "" {
			break
		}
	}
	if first == "" {
		return 0
	}
	n := 0
	for line := range strings.SplitSeq(text, "\n") {
		n++
		if squeeze(line) == first {
			return n
		}
	}
	return 0
}
