package history

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/gif"  // to know the size of pictures
	_ "image/jpeg" // likewise
	_ "image/png"  // likewise
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/merge"
)

// FileDiff says how one file differs between two revisions. From is nil when
// the file was made, To when it was deleted.
type FileDiff struct {
	ID      string     `json:"id"`
	Path    string     `json:"path"`
	Kind    DiffKind   `json:"kind"`
	From    *api.Entry `json:"from,omitempty"`
	To      *api.Entry `json:"to,omitempty"`
	Summary string     `json:"summary"` // one plain sentence
	Added   int        `json:"added"`   // lines
	Removed int        `json:"removed"`
	Hunks   []Hunk     `json:"hunks,omitempty"`
}

// DiffKind says what a FileDiff could compare.
type DiffKind string

const (
	TextDiff   DiffKind = "text"
	BinaryDiff DiffKind = "binary" // or too large to compare by line
	SameDiff   DiffKind = "same"   // only the name or nothing changed
)

// Hunk is a run of changed lines with the lines around it. Lines count from 1.
type Hunk struct {
	FromLine  int    `json:"from_line"`
	FromCount int    `json:"from_count"`
	ToLine    int    `json:"to_line"`
	ToCount   int    `json:"to_count"`
	Lines     []Line `json:"lines"`
}

// Line is one line of a hunk. Op is " ", "-" or "+".
type Line struct {
	Op   string `json:"op"`
	Text string `json:"text"`
	// Open is set when the file ends here without a line end.
	Open bool `json:"open,omitempty"`
}

const around = 3

// Diff compares two revisions of a file. Rev 0 is the current one.
func Diff(ctx context.Context, d api.Drive, id string, from, to int64) (FileDiff, error) {
	var sides [2]api.Manifest
	for i, rev := range []int64{from, to} {
		var err error
		if sides[i], err = d.Manifest(ctx, id, rev); isGone(err) && rev != 0 {
			return FileDiff{}, api.Errorf(api.CodeNotFound, "There is no version %d of it here.", rev)
		} else if err != nil {
			return FileDiff{}, err
		}
	}
	return compare(ctx, d, &sides[0], &sides[1])
}

// DiffLast compares a file with its content before the last edit.
func DiffLast(ctx context.Context, d api.Drive, id string) (FileDiff, error) {
	var now *api.Entry
	for before := int64(0); ; {
		page, err := visibleHistory(ctx, d, api.HistoryOptions{ID: id, Before: before})
		if err != nil {
			return FileDiff{}, err
		}
		for i, c := range page.Changes {
			// History lists the final op first. Only that state can be read at this revision.
			if i > 0 && c.Seq == page.Changes[i-1].Seq {
				continue
			}
			switch e := c.Entry; {
			case e.Deleted:
			case now == nil:
				now = &e
			case e.CID != now.CID:
				return Diff(ctx, d, id, e.Rev, now.Rev)
			}
		}
		if !page.More {
			break
		}
		before = page.Next
	}
	if now == nil {
		return FileDiff{}, api.Errorf(api.CodeNotFound, "There is no such file.")
	}
	m, err := d.Manifest(ctx, id, now.Rev)
	if err != nil {
		return FileDiff{}, err
	}
	return compare(ctx, d, nil, &m)
}

// Against compares what a file held with what it would hold.
func Against(path string, from, to []byte) FileDiff {
	f := FileDiff{Path: path, Kind: TextDiff}
	f.lines(from, to)
	return f
}

// DiffCommit says what one commit did to every file.
func DiffCommit(ctx context.Context, d api.Drive, seq int64) ([]FileDiff, error) {
	changes, err := Selection{Seqs: []int64{seq}}.changes(ctx, d)
	if err != nil {
		return nil, err
	}
	last := map[string]int{}
	movedFrom := map[string]string{}
	for i, c := range changes {
		last[c.Entry.ID] = i
		// The last op has the final content, but the first move names the original file.
		if c.Kind == api.OpMove && movedFrom[c.Entry.ID] == "" {
			movedFrom[c.Entry.ID] = c.From
		}
	}
	var picked []api.Change
	for i, c := range changes {
		if last[c.Entry.ID] == i {
			picked = append(picked, c)
		}
	}
	all := make([]FileDiff, len(picked))
	err = each(ctx, len(picked), func(ctx context.Context, i int) (err error) {
		c := picked[i]
		all[i], err = diffChange(ctx, d, c, movedFrom[c.Entry.ID])
		return err
	})
	slices.SortFunc(all, func(a, b FileDiff) int { return strings.Compare(a.Path, b.Path) })
	return all, err
}

func diffChange(ctx context.Context, d api.Drive, c api.Change, movedFrom string) (FileDiff, error) {
	f := FileDiff{ID: c.Entry.ID, Path: c.Entry.Path, Kind: SameDiff, To: &c.Entry}
	if c.Entry.Kind == api.Folder {
		switch c.Kind {
		case api.OpMkdir:
			f.Summary = "New folder."
		case api.OpMove:
			f.Summary = "Folder path unchanged."
			if movedFrom != f.Path {
				f.Summary = "Folder moved from " + movedFrom + "."
			}
		case api.OpDelete:
			f.Summary = "Folder deleted."
		case api.OpRestore:
			f.Summary = "Folder brought back."
		}
		return f, nil
	}
	before, err := previous(ctx, d, c)
	if err != nil {
		return f, err
	}
	var from, to *api.Manifest
	if before != nil {
		m, err := d.Manifest(ctx, c.Entry.ID, before.Rev)
		if err != nil && !isGone(err) {
			return f, err
		}
		if err == nil {
			from = &m
		}
	}
	if !c.Entry.Deleted {
		m, err := d.Manifest(ctx, c.Entry.ID, c.Entry.Rev)
		if err != nil {
			if isGone(err) {
				f.Summary = "This version is gone for good."
				return f, nil
			}
			return f, err
		}
		to = &m
	}
	f, err = compare(ctx, d, from, to)
	f.ID, f.Path = c.Entry.ID, c.Entry.Path
	if before == nil {
		movedFrom = c.From
	}
	if movedFrom != "" && movedFrom != c.Entry.Path && (c.Kind == api.OpMove || c.Kind == api.OpPut) {
		if f.Kind == SameDiff && f.From.Exec == f.To.Exec {
			f.Summary = ""
		}
		f.Summary = strings.TrimSpace("Moved from " + movedFrom + ". " + f.Summary)
	}
	if c.Kind == api.OpRestore && before == nil {
		f.Summary = "Brought back from the trash."
	}
	return f, err
}

// previous returns the file as it was before a change, or nil if it was not there.
func previous(ctx context.Context, d api.Drive, c api.Change) (*api.Entry, error) {
	page, err := visibleHistory(ctx, d, api.HistoryOptions{ID: c.Entry.ID, Before: c.Seq, Limit: 1})
	if err != nil || len(page.Changes) == 0 {
		return nil, err
	}
	// The newest change of a commit comes first.
	if e := page.Changes[0].Entry; !e.Deleted || c.Entry.Deleted {
		return &e, nil
	}
	return nil, nil
}

func compare(ctx context.Context, d api.Drive, from, to *api.Manifest) (FileDiff, error) {
	return compareOn(ctx, [2]api.Drive{d, d}, from, to)
}

// compareOn compares versions that are in different drives.
func compareOn(ctx context.Context, on [2]api.Drive, from, to *api.Manifest) (FileDiff, error) {
	f := FileDiff{}
	var texts [2][]byte
	small := true
	for i, m := range []*api.Manifest{from, to} {
		if m == nil {
			continue
		}
		f.ID, f.Path = m.Entry.ID, m.Entry.Path
		if i == 0 {
			f.From = &m.Entry
		} else {
			f.To = &m.Entry
		}
		small = small && m.Entry.Size <= merge.MaxSize
	}
	if from != nil && to != nil && from.Entry.CID == to.Entry.CID {
		f.Kind, f.Summary = SameDiff, "Nothing in it changed."
		if from.Entry.Exec != to.Entry.Exec {
			f.Summary = "It can no longer be run as a program."
			if to.Entry.Exec {
				f.Summary = "It can be run as a program now."
			}
		}
		return f, nil
	}
	readable := small
	for i, m := range []*api.Manifest{from, to} {
		if m == nil || !small {
			continue
		}
		var err error
		if _, texts[i], err = api.ReadFile(ctx, on[i], m.Entry.ID, m.Entry.Rev, merge.MaxSize); err != nil {
			return f, err
		}
		readable = readable && utf8.Valid(texts[i]) && bytes.IndexByte(texts[i], 0) < 0
	}
	if readable {
		f.Kind = TextDiff
		f.lines(texts[0], texts[1])
		return f, nil
	}
	f.Kind, f.Summary = BinaryDiff, binarySummary(from, to, texts)
	return f, nil
}

func binarySummary(from, to *api.Manifest, data [2][]byte) string {
	// Two sizes that round alike are still not the same.
	exact := from != nil && to != nil && from.Entry.Size != to.Entry.Size && bytesText(from.Entry.Size) == bytesText(to.Entry.Size)
	look := func(m *api.Manifest, data []byte) string {
		size := bytesText(m.Entry.Size)
		if exact {
			size = fmt.Sprintf("%d bytes", m.Entry.Size)
		}
		if c, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
			return fmt.Sprintf("%s, %d × %d pixels", size, c.Width, c.Height)
		}
		return size
	}
	switch {
	case from == nil:
		return "New file, " + look(to, data[1]) + "."
	case to == nil:
		return "Deleted, " + look(from, data[0]) + "."
	}
	was, is := look(from, data[0]), look(to, data[1])
	text := "Was " + was + ", is " + is + "."
	if was == is {
		text = "Changed, still " + is + "."
	}
	if len(to.Blocks) > 1 {
		had := map[string]bool{}
		for _, b := range from.Blocks {
			had[b] = true
		}
		same := 0
		for _, b := range to.Blocks {
			if had[b] {
				same++
			}
		}
		text += fmt.Sprintf(" %d%% of the blocks in the second version also appear in the first.", same*100/len(to.Blocks))
	}
	return text
}

func bytesText(n int64) string {
	switch {
	case n < 1000:
		return fmt.Sprintf("%d bytes", n)
	case n < 1000*1000:
		return fmt.Sprintf("%.1f KB", float64(n)/1000)
	case n < 1000*1000*1000:
		return fmt.Sprintf("%.1f MB", float64(n)/1e6)
	}
	return fmt.Sprintf("%.1f GB", float64(n)/1e9)
}

func cutLines(text []byte) []string {
	lines := strings.SplitAfter(string(text), "\n")
	if last := len(lines) - 1; lines[last] == "" {
		return lines[:last]
	}
	return lines
}

func (f *FileDiff) lines(from, to []byte) {
	a, b := cutLines(from), cutLines(to)
	edits := script(a, b)
	line := func(op, text string) Line {
		plain := strings.TrimSuffix(text, "\n")
		return Line{op, plain, plain == text}
	}
	for i := 0; i < len(edits); {
		e := edits[i]
		h := Hunk{FromLine: max(0, e.lo-around), ToLine: max(0, e.from-around)}
		at := h.FromLine
		if e.lo-at < e.from-h.ToLine {
			h.ToLine = e.from - (e.lo - at)
		}
		for ; i < len(edits) && edits[i].lo-at <= 2*around; i++ {
			e = edits[i]
			for ; at < e.lo; at++ {
				h.Lines = append(h.Lines, line(" ", a[at]))
			}
			for ; at < e.hi; at++ {
				h.Lines = append(h.Lines, line("-", a[at]))
				f.Removed++
			}
			for _, text := range b[e.from:e.to] {
				h.Lines = append(h.Lines, line("+", text))
				f.Added++
			}
		}
		for end := min(len(a), at+around); at < end; at++ {
			h.Lines = append(h.Lines, line(" ", a[at]))
		}
		h.FromCount = at - h.FromLine
		for _, l := range h.Lines {
			if l.Op != "-" {
				h.ToCount++
			}
		}
		// An empty side counts from the line before it.
		if h.FromCount > 0 {
			h.FromLine++
		}
		if h.ToCount > 0 {
			h.ToLine++
		}
		f.Hunks = append(f.Hunks, h)
	}
	lines := func(n int) string {
		if n == 1 {
			return "1 line"
		}
		return fmt.Sprintf("%d lines", n)
	}
	switch {
	case f.From == nil && f.To != nil:
		f.Summary = "New file, " + lines(f.Added) + "."
	case f.From != nil && f.To == nil:
		f.Summary = "Deleted, " + lines(f.Removed) + "."
	default:
		f.Summary = lines(f.Added) + " added, " + lines(f.Removed) + " removed."
	}
}

// change says that a[lo:hi] became b[from:to].
type change struct{ lo, hi, from, to int }

// script finds a short way from a to b. Past a limit it replaces the whole middle.
func script(a, b []string) []change {
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	n, m := len(a), len(b)
	for n > start && m > start && a[n-1] == b[m-1] {
		n--
		m--
	}
	if start == n && start == m {
		return nil
	}
	const limit = 2000
	x, y := a[start:n], b[start:m]
	reach := make([]int, 2*limit+3)
	mid := limit + 1
	var trace [][]int
	for d := 0; d <= limit; d++ {
		trace = append(trace, slices.Clone(reach[mid-d-1:mid+d+2]))
		for k := -d; k <= d; k += 2 {
			var i int
			if k == -d || k != d && reach[mid+k-1] < reach[mid+k+1] {
				i = reach[mid+k+1]
			} else {
				i = reach[mid+k-1] + 1
			}
			for i < len(x) && i-k < len(y) && x[i] == y[i-k] {
				i++
			}
			if reach[mid+k] = i; i >= len(x) && i-k >= len(y) {
				return trail(trace, len(x), len(y), start)
			}
		}
	}
	return []change{{start, n, start, m}}
}

// trail walks the search back and joins its steps into changes.
func trail(trace [][]int, i, j, start int) []change {
	var all []change
	for d := len(trace) - 1; d > 0; d-- {
		reach := trace[d]
		at := func(k int) int { return reach[k+d+1] }
		k := i - j
		down := k == -d || k != d && at(k-1) < at(k+1)
		var fromI, fromJ int
		if down {
			fromI = at(k + 1)
			fromJ = fromI - k - 1
		} else {
			fromI = at(k - 1)
			fromJ = fromI - k + 1
		}
		c := change{start + fromI, start + fromI, start + fromJ, start + fromJ}
		if down {
			c.to++
		} else {
			c.hi++
		}
		if n := len(all); n > 0 && all[n-1].lo == c.hi && all[n-1].from == c.to {
			all[n-1].lo, all[n-1].from = c.lo, c.from
		} else {
			all = append(all, c)
		}
		i, j = fromI, fromJ
	}
	slices.Reverse(all)
	return all
}
