package merge

import (
	"hash/maphash"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Levels of titles are 1 to 6. A label such as "Keep these:" stands for one block.
const labelLevel = 7

func headingMark(mark string) func(string) int {
	return func(line string) int {
		text := strings.TrimLeft(line, " ")
		if len(line)-len(text) > 3 || mark == "*" && len(line) != len(text) {
			return 0
		}
		rest := strings.TrimLeft(text, mark)
		if n := len(text) - len(rest); n > 0 && n <= 6 && (rest == "" || rest[0] == ' ' || rest[0] == '\t') && (rest != "" || mark == "#") {
			return n
		}
		return 0
	}
}

func textileTitle(line string) int {
	if len(line) > 3 && line[0] == 'h' && line[1] >= '1' && line[1] <= '6' && line[2] == '.' {
		return int(line[1] - '0')
	}
	return 0
}

func texTitle(line string) int {
	for level, name := range []string{`\part`, `\chapter`, `\section`, `\subsection`, `\subsubsection`, `\paragraph`} {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), name); ok && (strings.HasPrefix(rest, "{") || strings.HasPrefix(rest, "*") || strings.HasPrefix(rest, "[")) {
			return level + 1
		}
	}
	return 0
}

func sectionTitle(line string) int {
	if line = strings.TrimSpace(line); strings.HasPrefix(line, "[") && strings.Contains(line, "]") {
		return 2
	}
	return 0
}

var (
	fence   = regexp.MustCompile("^ {0,3}(```+|~~~+)")
	release = regexp.MustCompile(`(?i)^\[?(unreleased|v?\d+\.\d+[\w.+-]*)\]?( .{0,30})?\s*$`) // in a changelog
)

// underlined says how a line under a title makes it one: 1, 2 or 0.
func underlined(line string) int {
	switch line = strings.TrimSpace(line); {
	case line == "":
	case strings.Trim(line, "=") == "":
		return 1
	case strings.Trim(line, "-") == "":
		return 2
	}
	return 0
}

// ruled reports whether a line is a title like "== Declined ==".
func ruled(line string) bool {
	text := strings.Trim(line, "=-*~# ")
	n := strings.Index(line, text)
	return text != "" && n > 2 && line[n-1] == ' ' && strings.Trim(line[:n-1], line[:1]) == "" && strings.TrimSpace(line[n+len(text):]) == line[:n-1]
}

// frontMatter returns the last line of the settings at the top of notes, or -1.
func frontMatter(all []string) int {
	if len(all) > 0 && (all[0] == "---" || all[0] == "+++") {
		return 1 + slices.Index(all[1:], all[0])
	}
	return -1
}

// titles gives every line that heads others its level, and 0 to the rest.
func (j *job) titles(all []string) []int {
	levels := make([]int, len(all))
	if j.kind.title == nil {
		return levels
	}
	open, front := "", frontMatter(all)
	for i, line := range all {
		if i <= front {
			continue
		}
		if len(line) > 0 && (line[0] == '`' || line[0] == '~' || line[0] == ' ') {
			if f := fence.FindStringSubmatch(line[:min(len(line), 200)]); f != nil {
				switch {
				case open == "":
					open = f[1]
				case strings.HasPrefix(f[1], open) && strings.Trim(line, " "+open[:1]) == "":
					open = ""
				}
				continue
			}
		}
		if open != "" || len(line) > 1000 || blank(line) {
			continue
		}
		if levels[i] = j.kind.title(line); levels[i] > 0 || j.kind.family == settings {
			continue
		}
		alone := (i == 0 || blank(all[i-1])) && (i+1 == len(all) || blank(all[i+1]))
		switch {
		case i+1 < len(all) && underlined(all[i+1]) > 0 && underlined(line) == 0 && !bullet.MatchString(line) && !tableRow.MatchString(line):
			levels[i] = underlined(all[i+1])
		case alone && release.MatchString(line), ruled(line):
			levels[i] = 2
		case strings.ContainsRune(":：", lastRune(strings.TrimRight(line, " *_\t"))), strings.HasPrefix(line, "**") && strings.Index(line[2:], "**") == len(strings.TrimSpace(line))-4:
			levels[i] = labelLevel
		}
	}
	return levels
}

var seed = maphash.MakeSeed()

func hash(above uint64, text string) uint64 {
	return maphash.Comparable(seed, struct {
		above uint64
		text  string
	}{above, text})
}

// titled is what a title says, without the marks around it.
func titled(line string) string {
	return strings.Join(strings.FieldsFunc(line, func(r rune) bool { return strings.ContainsRune(" \t#=[]*_:", r) }), " ")
}

// above gives every line a number for what it is under: the titles, an open code
// block or comment, the header of a table. several says that the file has more
// than one title of level 1. Otherwise that is the title of the whole file, and
// stands only for the lines right below it.
func (j *job) above(all []string, several bool) []uint64 {
	under := make([]uint64, len(all))
	levels := j.titles(all)
	var path [labelLevel + 1]uint64
	open, label, head := "", 0, uint64(0)
	entry := func(line string) bool { return bullet.MatchString(line) || step.MatchString(line) || indent(line) > 0 }
	comments := marks[:2]
	if j.kind.family == code || j.kind.family == markup {
		comments = marks
	} else if j.kind.family == prose {
		comments = append(marks[1:2:2], noteMarks...)
	}
	front, listed := -1, false
	if j.kind.family == prose {
		front = frontMatter(all)
	}
	for i, line := range all {
		if i <= front {
			under[i] = hash(0, "front matter")
			continue
		}
		empty := blank(line)
		if level := levels[i]; level > 0 && open == "" {
			clear(path[level:])
			label = 1
		} else if path[labelLevel] != 0 && !empty {
			// A label holds for what is right below it, or for a list with blank lines.
			if label > 1 && blank(all[i-1]) && !(entry(line) && listed) {
				path[labelLevel] = 0
			}
			label, listed = 2, entry(line)
		}
		sum := uint64(0)
		for level, title := range path {
			if title != 0 && (level != 1 || several || path[2]|path[3]|path[4]|path[5]|path[6] == 0) {
				sum = hash(sum, string(rune('0'+level))) ^ title
			}
		}
		if j.kind.family == prose && tableRow.MatchString(line[:min(len(line), maxLine)]) {
			if head == 0 {
				head = hash(0, strings.Join(tableCells(line), "|"))
			} else {
				sum = hash(sum, "table") ^ head
			}
		} else {
			head = 0
		}
		if open != "" {
			sum = hash(sum, open)
		}
		under[i] = sum
		if level := levels[i]; level > 0 && open == "" {
			path[level] = hash(uint64(level), titled(line))
		}
		if j.kind.family == prose {
			if f := fence.FindStringSubmatch(line[:min(len(line), 200)]); f != nil && (open == "" || strings.HasPrefix(f[1], open) && strings.Trim(line, " "+open[:1]) == "") {
				if open == "" {
					open = f[1]
				} else {
					open = ""
				}
				continue
			}
		}
		if open == "" || open[0] != '`' && open[0] != '~' {
			open = marked(line, open, comments)
		}
	}
	return under
}

var (
	marks     = [][2]string{{"/*", "*/"}, {"<!--", "-->"}, {`"""`, `"""`}, {"'''", "'''"}}
	noteMarks = [][2]string{{`\iffalse`, `\fi`}, {`\begin{comment}`, `\end{comment}`}, {"#+begin_", "#+end_"}, {"////", "////"}}
)

// marked returns the mark that is open after a line.
func marked(line, open string, among [][2]string) string {
	for i := 0; i < len(line); {
		if open == "" {
			if strings.IndexByte("/<\"'\\#", line[i]) >= 0 {
				for _, m := range among {
					// "src/*.go" opens no comment.
					glob := m[0] == "/*" && i > 0 && !strings.ContainsRune(" \t;,(){", rune(line[i-1]))
					if strings.HasPrefix(line[i:], m[0]) && !glob {
						open = m[0]
						i += len(open) - 1
						break
					}
				}
			}
			i++
			continue
		}
		end := ""
		for _, m := range among {
			if m[0] == open {
				end = m[1]
			}
		}
		at := strings.Index(line[i:], end)
		if at < 0 {
			return open
		}
		i += at + len(end)
		open = ""
	}
	return open
}

// tableCells cuts a table row at its bars, leaving out the bars that open and close it.
func tableCells(row string) []string {
	row = strings.TrimSpace(row)
	row = strings.TrimSuffix(strings.TrimPrefix(row, "|"), "|")
	var cells []string
	start := 0
	for i := 0; i < len(row); i++ {
		switch row[i] {
		case '\\':
			i++
		case '|':
			cells = append(cells, strings.TrimSpace(row[start:i]))
			start = i + 1
		}
	}
	return append(cells, strings.TrimSpace(row[start:]))
}

func blank(line string) bool { return strings.TrimSpace(line) == "" }

func size(all []string) (n int) {
	for _, line := range all {
		n += len(line) + 1
	}
	return n
}

func lastRune(text string) rune {
	r, _ := utf8.DecodeLastRuneInString(text)
	return r
}

func indent(line string) int { return len(line) - len(strings.TrimLeft(line, " \t")) }

var (
	bullet    = regexp.MustCompile(`^(\s*[-*+•])\s+\S`)
	tableRow  = regexp.MustCompile(`^\s*\|.*\|\s*$`)
	tableRule = regexp.MustCompile(`^\s*\|(\s*:?-+:?\s*\|)+\s*$`)
)
