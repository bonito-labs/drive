package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
	"github.com/bonito-labs/drive/internal/merge"
	"github.com/bonito-labs/drive/internal/names"
	"github.com/bonito-labs/drive/internal/rules"
)

// wants says in a few words what waits.
func wants(h api.Hold) string {
	if h.Reason == api.HeldByRule && len(h.Paths) > 0 {
		return "change " + clean(rules.Some(h.Paths, h.Files))
	}
	return "delete " + countFiles(h.Files)
}

func byRule(h api.Hold) string {
	if h.Rule == nil {
		return ""
	}
	return "  Rule: " + clean(rules.Title(*h.Rule)) + "\n"
}

// nothingNow reports whether the server refuses all of a hold as the drive is
// now. Only the server can tell, since whoever asked may see less than who decides.
func nothingNow(shown api.HeldDetail) bool {
	return shown.Would != nil && shown.Would.Applied == 0 && shown.Would.Stale > 0
}

// The trial returns both file and folder paths in sorted order.
func deletedBelow(roots []string, folder string) bool {
	prefix := folder + "/"
	i, _ := slices.BinarySearch(roots, prefix)
	return i < len(roots) && strings.HasPrefix(roots[i], prefix)
}

// DeletedFolders lists paths, so one name need not mean one folder.
func movesToDeletedFolder(shown api.HeldDetail) bool {
	if shown.Would == nil || len(shown.DeletedFolders) == 0 {
		return false
	}
	for _, c := range shown.Commits {
		if c.Stale {
			continue
		}
		for i, op := range c.Ops {
			if op.Kind != api.OpMove || len(c.Outcomes) == len(c.Ops) && c.Outcomes[i] == api.Unchanged {
				continue
			}
			to := norm.NFC.String(op.To)
			if _, found := slices.BinarySearch(shown.DeletedFolders, to); found || deletedBelow(shown.DeletedFolders, to) {
				return true
			}
		}
	}
	return false
}

// showHeld writes what the commits of a hold do to each file. With extra,
// the files that go have already been listed.
func showHeld(ctx context.Context, w io.Writer, d api.Drive, shown api.HeldDetail, extra bool) error {
	out := bufio.NewWriter(w)
	if nothingNow(shown) {
		fmt.Fprintln(out, "\nA yes changes nothing now. The drive would refuse this request.")
		return out.Flush()
	}
	// Goes covers the whole hold. Only a single delete can safely
	// take credit for every file under its path.
	deletes := 0
	if !extra && len(shown.Commits) == 1 {
		for _, op := range shown.Commits[0].Ops {
			if op.Kind == api.OpDelete {
				deletes++
			}
		}
	}
	var goes []string
	if deletes == 1 && shown.Would != nil && shown.Would.Files == len(shown.Goes) {
		for _, p := range shown.Goes {
			goes = append(goes, names.Fold(p))
		}
		slices.Sort(goes)
	}
	partial := shown.Would != nil && shown.Would.Stale > 0
	if partial {
		fmt.Fprintf(out, "A yes leaves out %d of its %d commits.\n", shown.Would.Stale, shown.Would.Stale+shown.Would.Applied)
	}
	reused := extra && movesToDeletedFolder(shown)
	first := true
	// The trial applies the commits in sequence. A later ID can be
	// inside a parent that an earlier commit moved.
	var moves []heldMove
	earlierDelete := false
	for _, c := range shown.Commits {
		if c.Stale {
			continue
		}
		if extra && !slices.ContainsFunc(c.Ops, func(op api.Op) bool { return op.Kind != api.OpDelete }) {
			earlierDelete = earlierDelete || len(c.Ops) > 0
			continue
		}
		previewed := len(c.Outcomes) == len(c.Ops)
		// Keep large batches and older previews as summaries.
		ordered := reused && len(shown.Commits) == 1 && len(c.Ops) <= maxListed &&
			previewed && !shown.DeletedFoldersTruncated && len(shown.Goes) == shown.Would.Files
		if extra && first {
			if ordered {
				fmt.Fprintln(out, "Changes in order:")
			} else if partial && len(c.Outcomes) == 0 {
				fmt.Fprintln(out, "These are the other changes requested. This server does not say which commits it skips.")
			} else {
				fmt.Fprintln(out, "It also makes these changes:")
			}
			if reused && !ordered {
				fmt.Fprintln(out, "Deletions can happen between these changes. A moved folder may itself go to the trash.")
			}
		}
		first = false
		if c.Message != "" {
			fmt.Fprintf(out, "  Why: %s\n", visible(strings.ReplaceAll(strings.TrimSpace(c.Message), "\n", " ")))
		}
		v := heldView{ctx: ctx, out: out, d: d, goes: goes, detail: &shown, deleted: earlierDelete}
		if previewed {
			v.moves = moves
		}
		for i, op := range c.Ops {
			var outcome api.Outcome
			if previewed {
				outcome = c.Outcomes[i]
			}
			if op.Kind == api.OpDelete {
				v.deleted = true
				if ordered {
					v.deleteStep(op, outcome)
				}
				if extra {
					continue
				}
			}
			if err := v.show(op, outcome); err != nil {
				return err
			}
		}
		if previewed {
			moves = v.moves
		}
		earlierDelete = v.deleted
		if !extra {
			v.missed(shown.Hold.Paths)
		}
	}
	return out.Flush()
}

// heldView follows the files of one commit from op to op, since a file can be
// made in one place and then moved to where agents follow it.
type heldView struct {
	ctx     context.Context
	out     *bufio.Writer
	d       api.Drive
	moves   []heldMove
	files   []*heldFile
	dirs    []*heldFile // folders that came back
	told    []string    // files shown in full and folders made
	left    []string    // places that something was moved or deleted from
	detail  *api.HeldDetail
	deleted bool     // a delete preceded this op
	goes    []string // sorted, folded paths of the files a yes deletes, when all are known
}

// missed names what the server says agents or programs would follow and that was not shown.
func (v *heldView) missed(paths []string) {
	for _, p := range paths {
		at := names.Fold(p)
		told := slices.ContainsFunc(v.told, func(t string) bool { return names.Within(names.Fold(t), at) }) ||
			slices.ContainsFunc(v.left, func(t string) bool { return names.Within(at, names.Fold(t)) })
		if rules.Steers(p) && !told {
			fmt.Fprintf(v.out, "\nIt also changes %s, which is not shown here. Agents or programs would follow it. Say no unless you know what it says.\n", visible(p))
		}
	}
}

type heldMove struct{ from, to, id string }

// The bulk review already lists the trial's deletions. Place them between
// moves without looking up more IDs or trusting a caller's path beside an ID.
func (v *heldView) deleteStep(op api.Op, outcome api.Outcome) {
	if outcome != api.Applied {
		fmt.Fprintln(v.out, "\nDelete requested. The item itself stays unchanged.")
		return
	}
	path := norm.NFC.String(op.Path)
	if op.ID != "" {
		path = ""
		for _, m := range v.moves {
			if m.id == op.ID {
				path = m.to
			} else if path != "" && names.Within(path, m.from) {
				path = m.to + path[len(m.from):]
			}
		}
	}
	_, folder := slices.BinarySearch(v.detail.DeletedFolders, path)
	_, file := slices.BinarySearch(v.detail.Goes, path)
	if folder && !file {
		fmt.Fprintf(v.out, "\nDelete the folder %s\n", visible(path))
	} else if file && !folder {
		fmt.Fprintf(v.out, "\nDelete %s\n", visible(path))
	} else {
		fmt.Fprintln(v.out, "\nDelete an item from the list.")
	}
}

// heldFile is something that an earlier op of the commit made or changed.
type heldFile struct {
	id, path string
	size     int64
	exec     bool
	read     func() ([]byte, error)
}

func (v *heldView) show(op api.Op, outcome api.Outcome) error {
	op.Path, op.To = norm.NFC.String(op.Path), norm.NFC.String(op.To)
	now, err := entryOf(v.ctx, v.d, op, v.moves)
	if err != nil {
		return err
	}
	path := v.place(op, now)
	at := visible(cmp.Or(path, op.ID))
	switch {
	case op.Kind == api.OpDelete:
		v.delete(now, path, at, outcome)
	case op.Kind == api.OpPut:
		return v.put(op, now, path, at, outcome)
	case outcome == api.Unchanged:
		fmt.Fprintf(v.out, "\nLeave %s unchanged.\n", at)
	case op.Kind == api.OpMove:
		return v.move(op, now, path)
	case op.Kind == api.OpRestore:
		return v.restore(op, now, path)
	case op.Kind == api.OpMkdir:
		fmt.Fprintf(v.out, "\nMake the folder %s\n", at)
		v.told = append(v.told, path)
	default:
		fmt.Fprintf(v.out, "\n%s %s\n", visible(string(op.Kind)), at)
	}
	return nil
}

func (v *heldView) delete(now *heldEntry, path, at string, outcome api.Outcome) {
	// Earlier ops may have moved files into this folder. Count what goes
	// from the trial, without walking the folder again.
	n := 0
	if path != "" {
		prefix := names.Fold(path) + "/"
		i, _ := slices.BinarySearch(v.goes, prefix)
		for i < len(v.goes) && strings.HasPrefix(v.goes[i], prefix) {
			n++
			i++
		}
	}
	folder := n > 0 || now != nil && now.Kind == api.Folder
	if outcome == api.Unchanged {
		switch {
		case now != nil && now.gone:
			fmt.Fprintf(v.out, "\n%s was already deleted.\n", at)
		case folder:
			fmt.Fprintf(v.out, "\nKeep the folder %s\n", at)
			if n > 0 {
				fmt.Fprintf(v.out, "Delete %s inside it.\n", countFiles(n))
			}
		default:
			fmt.Fprintf(v.out, "\nKeep %s\nIt changed or was replaced, so a yes leaves it alone.\n", at)
		}
		return
	}
	v.gone(path)
	switch {
	case outcome == "":
		fmt.Fprintf(v.out, "\nAsked to delete %s\n", at)
	case n > 0:
		fmt.Fprintf(v.out, "\nDelete the folder %s with %s\n", at, countFiles(n))
	case folder:
		fmt.Fprintf(v.out, "\nDelete the folder %s and all that is in it\n", at)
	default:
		fmt.Fprintf(v.out, "\nDelete %s\n", at)
	}
}

// A merge changes an earlier version. Comparing the request with today's
// file would make another writer's work look as though it will be undone.
func (v *heldView) put(op api.Op, now *heldEntry, path, at string, outcome api.Outcome) error {
	id := op.ID
	if now != nil && now.Kind == api.File {
		id = now.ID
	}
	switch {
	case outcome == api.Unchanged:
		fmt.Fprintf(v.out, "\nLeave %s unchanged. The drive already has this edit.\n", at)
		v.told = append(v.told, path)
		return nil
	case outcome == api.Copied:
		fmt.Fprintf(v.out, "\nMake a conflict copy beside %s if needed.\n", at)
		id, now = "", nil
	case now != nil && now.gone:
		if outcome == api.Merged {
			fmt.Fprintf(v.out, "\nBring back %s with the proposed content\n", at)
		} else {
			fmt.Fprintf(v.out, "\nProposed save of %s\nThe original was deleted.\n", at)
		}
		now = nil
	case now == nil || now.Kind != api.File || outcome == api.Applied && op.Base == 0:
		fmt.Fprintf(v.out, "\nMake %s\n", at)
		now = nil
	case outcome == api.Merged:
		fmt.Fprintf(v.out, "\nMerge the edit into %s\n", at)
		base, err := v.version(now.ID, op.Base)
		if err != nil {
			return err
		}
		now = base
		if now != nil {
			fmt.Fprintf(v.out, "Showing the proposed edit against revision %d.\n", op.Base)
		} else {
			fmt.Fprintln(v.out, "Showing the proposed content. The original version is unavailable.")
		}
	case outcome == "" && op.Base != now.Rev:
		fmt.Fprintf(v.out, "\nProposed save of %s\nThis server does not say how it will handle the other changes.\n", at)
		now = nil
	default:
		fmt.Fprintf(v.out, "\nChange %s\n", at)
	}
	if op.Content == nil {
		return nil
	}
	f := &heldFile{id: id, path: path, size: op.Content.Size, exec: op.Exec, read: func() ([]byte, error) { return heldContent(v.ctx, v.d, op.Content) }}
	if outcome == api.Copied {
		// The copy gets a separate name. A later move of the original
		// must still show what is in the original.
		return v.showFile(f, nil)
	}
	return v.text(f, now)
}

// version is an earlier version of a file, or nil when it has none with that rev.
func (v *heldView) version(id string, rev int64) (*heldEntry, error) {
	if rev == 0 {
		return nil, nil
	}
	old, err := api.OpenFile(v.ctx, v.d, id, rev)
	if api.CodeOf(err) == api.CodeNotFound {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return &heldEntry{Entry: old.Entry}, nil
}

func (v *heldView) gone(path string) {
	if path != "" {
		v.left = append(v.left, path)
	}
}

// place is where the ops so far have taken what an op is about.
func (v *heldView) place(op api.Op, now *heldEntry) string {
	if op.ID == "" {
		return op.Path
	}
	for _, f := range slices.Concat(v.files, v.dirs) {
		if f.id == op.ID {
			return f.path
		}
	}
	if now == nil {
		return op.Path
	}
	path := now.Path
	for _, m := range v.moves {
		if names.Within(path, m.from) {
			path = m.to + path[len(m.from):]
		}
	}
	return path
}

func (v *heldView) restore(op api.Op, now *heldEntry, path string) error {
	if now == nil {
		fmt.Fprintf(v.out, "\nBring back %s\nIt cannot be found, so it cannot be shown here.\n", visible(cmp.Or(path, op.ID)))
		return nil
	}
	to := cmp.Or(op.To, path)
	if now.Kind == api.Folder {
		fmt.Fprintf(v.out, "\nBring back the folder %s\n", visible(to))
		v.dirs = append(v.dirs, &heldFile{id: now.ID, path: to})
		return v.coming(*now, to, false)
	}
	rev := cmp.Or(op.RestoreRev, now.Rev)
	fmt.Fprintf(v.out, "\nBring back version %d of %s\n", rev, visible(to))
	old, err := api.OpenFile(v.ctx, v.d, now.ID, rev)
	if err != nil {
		return err
	}
	if now.gone {
		now = nil
	}
	return v.text(v.stored(old.Entry, to), now)
}

func (v *heldView) stored(e api.Entry, path string) *heldFile {
	return &heldFile{id: e.ID, path: path, size: e.Size, exec: e.Exec, read: func() ([]byte, error) {
		_, data, err := api.ReadFile(v.ctx, v.d, e.ID, e.Rev, merge.MaxSize)
		return data, err
	}}
}

// text writes what a file holds after an op, against what it holds now, and
// remembers it for the ops that follow.
func (v *heldView) text(f *heldFile, now *heldEntry) error {
	v.files = slices.DeleteFunc(v.files, func(old *heldFile) bool { return old.path == f.path || f.id != "" && old.id == f.id })
	v.files = append(v.files, f)
	return v.showFile(f, now)
}

func (v *heldView) showFile(f *heldFile, now *heldEntry) error {
	if f.exec && (now == nil || !now.Exec) {
		fmt.Fprintln(v.out, "It can be run as a program.")
	}
	if tooLarge(v.out, f.path, f.size) {
		return nil
	}
	is, err := f.read()
	if err != nil {
		return err
	}
	var was []byte
	if now != nil && now.Size <= merge.MaxSize {
		if _, was, err = api.ReadFile(v.ctx, v.d, now.ID, now.Rev, merge.MaxSize); err != nil {
			return err
		}
	}
	showText(v.out, f.path, was, is)
	v.told = append(v.told, f.path)
	return nil
}

func (v *heldView) move(op api.Op, now *heldEntry, path string) error {
	fmt.Fprintf(v.out, "\nMove %s to %s\n", visible(cmp.Or(path, op.ID)), visible(op.To))
	known, uncertain := false, false
	if now != nil && !now.gone {
		known = true
		uncertain = now.Kind == api.Folder && v.changedContents(now.Path)
		if err := v.coming(*now, op.To, uncertain); err != nil {
			return err
		}
		v.moves = append(v.moves, heldMove{path, op.To, now.ID})
	}
	v.gone(path)
	if now != nil {
		v.gone(now.Path)
	}
	for _, f := range v.dirs {
		if path != "" && names.Within(f.path, path) {
			f.path, known = op.To+f.path[len(path):], true
		}
	}
	for _, f := range v.files {
		if path == "" || !names.Within(f.path, path) {
			continue
		}
		f.path, known = op.To+f.path[len(path):], true
		if err := v.follow(f, uncertain); err != nil {
			return err
		}
	}
	if !known {
		fmt.Fprintln(v.out, "It is not there now, so what it holds cannot be shown here.")
	}
	return nil
}

// follow writes the text of a file that comes to where agents follow it.
func (v *heldView) follow(f *heldFile, uncertain bool) error {
	if !rules.Steers(f.path) {
		return nil
	}
	if uncertain {
		fmt.Fprintf(v.out, "\nIf moved here, agents or programs would follow %s\n", visible(f.path))
	} else {
		fmt.Fprintf(v.out, "\nAgents or programs would follow %s\n", visible(f.path))
	}
	if f.exec {
		fmt.Fprintln(v.out, "It can be run as a program.")
	}
	if tooLarge(v.out, f.path, f.size) {
		return nil
	}
	text, err := f.read()
	if err == nil {
		showText(v.out, f.path, nil, text)
		v.told = append(v.told, f.path)
	}
	return err
}

// How many files coming names, and how many of those that agents follow it shows.
const maxNamed, maxShown = 50, 200

// The listing predates the request. Check every name this folder had
// before this move, including names it inherited from a moved parent.
func (v *heldView) changedContents(path string) bool {
	d := v.detail
	if !v.deleted {
		return false
	}
	if d.DeletedFoldersTruncated || d.Would == nil || d.Would.Files > len(d.Goes) {
		return true
	}
	below := func(p string) bool { return deletedBelow(d.DeletedFolders, p) || deletedBelow(d.Goes, p) }
	if below(path) {
		return true
	}
	for _, m := range v.moves {
		if names.Within(path, m.from) {
			path = m.to + path[len(m.from):]
			if below(path) {
				return true
			}
		} else if names.Within(m.from, path) {
			return true // a child already moved elsewhere
		}
	}
	return false
}

// coming writes what comes to a place with an entry that is or was in the drive.
// Of the files that agents or programs would follow there it shows the text.
func (v *heldView) coming(e heldEntry, to string, uncertain bool) error {
	with := "with"
	if uncertain {
		fmt.Fprintln(v.out, "These are possible destinations for current files. Earlier changes may move or delete them first.")
		with = "possibly"
	}
	named, shown := 0, 0
	show := func(f api.Entry) error {
		if !e.gone && slices.ContainsFunc(v.files, func(old *heldFile) bool { return old.id == f.ID }) {
			return nil // an earlier op changed it, and move shows it as that left it
		}
		file := v.stored(f, to+strings.TrimPrefix(f.Path, e.Path))
		if e.gone {
			v.files = append(v.files, file)
		}
		if !rules.Steers(file.path) {
			if named++; named <= maxNamed && e.Kind == api.Folder {
				fmt.Fprintf(v.out, "  %s %s\n", with, visible(file.path))
			}
			return nil
		}
		if shown++; shown > maxShown {
			return nil
		}
		return v.follow(file, uncertain)
	}
	if e.Kind == api.File {
		return show(e.Entry)
	}
	if err := e.files(v.ctx, v.d, show); err != nil {
		return err
	}
	if named > maxNamed {
		fmt.Fprintf(v.out, "  and %d more\n", named-maxNamed)
	}
	if shown > maxShown {
		fmt.Fprintf(v.out, "\n%d more files that agents or programs would follow are not shown here. Look at them before you say yes.\n", shown-maxShown)
	}
	return nil
}

// heldEntry is what an op is about: as it is now, or as it last was.
type heldEntry struct {
	api.Entry
	gone bool
	asOf int64 // for a folder that is gone, when it was still there
}

// files calls fn with every file in a folder.
func (e heldEntry) files(ctx context.Context, d api.Drive, fn func(api.Entry) error) error {
	return eachEntry(ctx, d, api.ListOptions{Folder: e.Path, Recursive: true, AsOf: e.asOf}, func(all []api.Entry) error {
		for _, f := range all {
			if f.Kind == api.File {
				if err := fn(f); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// entryOf finds what an op is about, or nil. moves are those that the commit
// makes before it.
func entryOf(ctx context.Context, d api.Drive, op api.Op, moves []heldMove) (*heldEntry, error) {
	if op.ID != "" {
		return entryByID(ctx, d, op.ID)
	}
	path := op.Path
	for _, m := range slices.Backward(moves) {
		if names.Within(path, m.to) {
			path = m.from + path[len(m.to):]
		}
	}
	if path == "" {
		return nil, nil
	}
	e, err := d.Stat(ctx, path)
	if api.CodeOf(err) == api.CodeNotFound {
		return nil, nil
	}
	return &heldEntry{Entry: e}, err
}

func entryByID(ctx context.Context, d api.Drive, id string) (*heldEntry, error) {
	if m, err := d.Manifest(ctx, id, 0); err == nil {
		return &heldEntry{Entry: m.Entry}, nil
	}
	page, err := d.History(ctx, api.HistoryOptions{ID: id, Limit: 100})
	if err != nil {
		if api.CodeOf(err) == api.CodeNotFound {
			err = nil
		}
		return nil, err
	}
	if len(page.Changes) == 0 {
		return nil, nil
	}
	last := page.Changes[0].Entry
	if last.Deleted {
		e := &heldEntry{Entry: last, gone: true, asOf: last.Rev - 1}
		for _, c := range page.Changes {
			if !c.Entry.Deleted {
				e.Rev = c.Entry.Rev
				break
			}
		}
		return e, nil
	}
	if e, err := d.Stat(ctx, last.Path); err == nil && e.ID == id {
		return &heldEntry{Entry: e}, nil
	}
	// A folder above it was moved or deleted.
	var found *heldEntry
	err = eachEntry(ctx, d, api.ListOptions{Recursive: true}, func(all []api.Entry) error {
		for _, e := range all {
			if e.ID == id {
				found = &heldEntry{Entry: e}
			}
		}
		return nil
	})
	if found == nil && last.Kind == api.File {
		found = &heldEntry{Entry: last, gone: true}
	}
	return found, err
}

func tooLarge(out *bufio.Writer, path string, size int64) bool {
	if size <= merge.MaxSize {
		return false
	}
	fmt.Fprintf(out, "It is too large to show here: %d bytes.\n", size)
	if rules.Steers(path) {
		fmt.Fprintln(out, "Agents or programs would follow it. Say no unless you know what it says.")
	}
	return true
}

func plainText(data []byte) bool { return utf8.Valid(data) && bytes.IndexByte(data, 0) < 0 }

func showText(out *bufio.Writer, path string, was, is []byte) {
	if !plainText(is) {
		showReadable(out, path, is)
		return
	}
	if !plainText(was) {
		was = nil
	}
	f := history.Against("", was, is)
	fmt.Fprintln(out, visible(f.Summary))
	for _, h := range f.Hunks {
		crs, ended := 0, 0
		for _, l := range h.Lines {
			if !l.Open {
				ended++
				if strings.HasSuffix(l.Text, "\r") {
					crs++
				}
			}
		}
		for i := range h.Lines {
			text := h.Lines[i].Text
			if crs == ended { // line ends that differ are part of the change
				text = strings.TrimSuffix(text, "\r")
			}
			h.Lines[i].Text = visible(text)
		}
		showHunk(out, h, true)
	}
}

// How much of something that is not text is written.
const maxOdd, maxOddSteering = 2 << 10, 256 << 10

// showReadable writes something that is not text with each odd byte as its
// number. One such byte would otherwise hide what an agent still reads.
func showReadable(out *bufio.Writer, path string, data []byte) {
	fmt.Fprintf(out, "It is not text: %d bytes.\n", len(data))
	most := maxOdd
	if rules.Steers(path) {
		most = maxOddSteering
	}
	left := max(0, len(data)-most)
	data = data[:len(data)-left]
	var order binary.ByteOrder
	switch {
	case bytes.HasPrefix(data, []byte{0xFF, 0xFE}):
		order = binary.LittleEndian
	case bytes.HasPrefix(data, []byte{0xFE, 0xFF}):
		order = binary.BigEndian
	}
	if order != nil {
		var units []uint16
		for i := 2; i+1 < len(data); i += 2 {
			units = append(units, order.Uint16(data[i:]))
		}
		data = []byte(string(utf16.Decode(units)))
	}
	for line := range bytes.Lines(data) {
		var b strings.Builder
		for line = bytes.TrimSuffix(line, []byte{'\n'}); len(line) > 0; {
			r, n := utf8.DecodeRune(line)
			if r == utf8.RuneError && n == 1 {
				fmt.Fprintf(&b, "<%02X>", line[0])
			} else {
				b.WriteString(visible(string(r)))
			}
			line = line[n:]
		}
		fmt.Fprintf(out, "  %s\n", b.String())
	}
	if left > 0 {
		fmt.Fprintf(out, "%d more bytes are not shown here.\n", left)
		if rules.Steers(path) {
			fmt.Fprintln(out, "Agents or programs would follow it. Say no unless you know what it says.")
		}
	}
}

func heldContent(ctx context.Context, d api.Drive, c *api.Content) ([]byte, error) {
	if len(c.Blocks) == 0 {
		return c.Inline, nil
	}
	var all []byte
	for _, hash := range c.Blocks {
		r, err := d.ReadBlock(ctx, hash, 0, -1)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(r, api.BlockSize))
		if err := cmp.Or(err, r.Close()); err != nil {
			return nil, err
		}
		if all = append(all, data...); len(all) > merge.MaxSize {
			break
		}
	}
	return all, nil
}

// visible shows characters that cannot be seen by their number. An agent reads
// them, so the person who approves has to know that they are there.
func visible(s string) string {
	var b strings.Builder
	for _, r := range s {
		hidden := unsafeRune(r) && r != '\t' || unicode.In(r, unicode.Cf, unicode.Co) || r == 0x3164 || r == 0x115F || r == 0x1160 || r == 0xFFA0 ||
			r >= 0xE0000 && r <= 0xE0FFF || r == 0x034F
		if hidden {
			fmt.Fprintf(&b, "<U+%04X>", r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
