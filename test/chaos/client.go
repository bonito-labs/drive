package chaos

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/names"
)

// client is an honest machine: it keeps local copies, edits them, goes offline,
// and repeats a commit with the same key until it gets an answer.
type client struct {
	name    string
	grant   apitest.Grant
	rng     *rand.Rand
	d       api.Drive // as the network lets it through
	rec     *Record
	blob    int // size of the large files it writes
	count   int
	offline bool

	docs    []*doc
	replica map[string]api.Entry
	after   int64
	pending *Attempt
	held    bool // the pending commit waits for a person
	then    func()
	person  *client      // who settles held deletes
	review  *reviewCheck // evidence the checker still needs, even after a client restart
}

type reviewCheck struct{ id, mark string }

type doc struct {
	id, path string
	base     int64
	text     []string
	adds     []string
	dirty    bool
}

var (
	folders = []string{"team", "a", "team/x", "b", "a/deep"}
	files   = []string{"notes.md", "todo.txt", "plan.md", "log.txt", "blob.bin"}
)

func (c *client) somewhere() string {
	if c.rng.IntN(3) == 0 {
		return "team/notes.md"
	}
	p := files[c.rng.IntN(len(files))]
	if i := c.rng.IntN(len(folders) + 1); i > 0 {
		p = folders[i-1] + "/" + p
	}
	if !names.Within(p, c.grant.Prefix) {
		p = c.grant.Prefix + "/" + p
	}
	return p
}

func (c *client) line() string {
	c.count++
	return fmt.Sprintf("%s line %d", c.name, c.count)
}

func text(l []string) []byte { return []byte(strings.Join(l, "\n") + "\n") }

// restart is kill -9: everything in memory is gone and nobody will ask again
// about a commit without an answer.
func (c *client) restart() {
	c.docs, c.replica, c.after, c.pending, c.then, c.held = nil, map[string]api.Entry{}, 0, nil, nil, false
}

// step does one small thing, so that the work of several clients interleaves.
func (c *client) step(ctx context.Context) {
	roll := c.rng.IntN(100)
	if c.offline {
		if roll < 12 {
			c.offline = false
		} else {
			c.edit()
		}
		return
	}
	if c.pending != nil {
		if roll < 70 {
			c.send(ctx)
		} else if c.held && roll < 80 {
			c.pending, c.then, c.held = nil, nil, false
		} else {
			c.edit()
		}
		return
	}
	switch {
	case roll < 3:
		c.offline = true
	case roll < 4:
		c.restart()
	case roll < 16:
		c.sync(ctx)
	case roll < 30:
		c.open(ctx)
	case roll < 50:
		c.edit()
	case roll < 72:
		c.save(ctx)
	case roll < 78:
		c.create(ctx)
	case roll < 84:
		c.move(ctx)
	case roll < 88:
		c.remove(ctx)
	case roll < 90:
		c.removeFolder(ctx)
	case roll < 94:
		c.restore(ctx)
	case roll < 97:
		c.several(ctx)
	case roll < 98:
		c.mkdir(ctx)
	case roll < 99 && c.person == c:
		c.decide(ctx)
	default:
		c.large(ctx)
	}
}

func (c *client) stat(ctx context.Context, p string) (api.Entry, bool) {
	l := look{client: c.name, path: p, start: c.rec.now()}
	e, err := c.d.Stat(ctx, p)
	switch {
	case err == nil:
		l.entry = &e
	case api.CodeOf(err) != api.CodeNotFound:
		return e, false
	}
	c.rec.looked(l)
	return e, err == nil
}

func (c *client) open(ctx context.Context) {
	e, ok := c.stat(ctx, c.somewhere())
	if !ok || e.Kind != api.File || e.Size > api.MaxInline {
		return
	}
	data, err := apitest.ReadAll(ctx, c.d, e.ID, e.Rev)
	if err != nil {
		c.unread(e, err)
		return
	}
	if len(c.docs) > 4 {
		if i := slices.IndexFunc(c.docs, func(d *doc) bool { return !d.dirty }); i >= 0 {
			c.docs = slices.Delete(c.docs, i, i+1)
		}
	}
	c.docs = append(c.docs, &doc{id: e.ID, path: e.Path, base: e.Rev, text: strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")})
}

// unread reports a read that failed for a reason other than the network or a file that just went away.
func (c *client) unread(e api.Entry, err error) {
	if !lostTouch(err) && api.CodeOf(err) != api.CodeNotFound {
		c.rec.complain("%s could not read %s at rev %d: %v", c.name, e.Path, e.Rev, err)
	}
}

func (c *client) edit() {
	if len(c.docs) == 0 {
		return
	}
	d := c.docs[c.rng.IntN(len(c.docs))]
	i := c.rng.IntN(len(d.text))
	switch roll := c.rng.IntN(10); {
	case len(d.text) > 60:
		d.text = slices.Clone(d.text[len(d.text)/2:])
	case roll < 6:
		line := c.line()
		d.text, d.adds = slices.Insert(slices.Clone(d.text), i, line), append(d.adds, line)
	case roll < 8:
		line := c.line()
		d.text, d.adds = slices.Clone(d.text), append(d.adds, line)
		d.text[i] = line
	case len(d.text) > 3:
		d.text = slices.Delete(slices.Clone(d.text), i, i+1)
	}
	d.adds = slices.DeleteFunc(slices.Clone(d.adds), func(l string) bool { return !slices.Contains(d.text, l) })
	d.dirty = true
}

func (c *client) policy() api.OnConflict {
	return []api.OnConflict{api.Copy, api.Copy, api.Merge, api.Refuse}[c.rng.IntN(4)]
}

func (c *client) save(ctx context.Context) {
	i := slices.IndexFunc(c.docs, func(d *doc) bool { return d.dirty })
	if i < 0 {
		return
	}
	d := c.docs[i]
	body := text(d.text)
	op := api.Op{Kind: api.OpPut, ID: d.id, Base: d.base, OnConflict: c.policy(), Content: &api.Content{Size: int64(len(body)), Inline: body}}
	if c.rng.IntN(4) == 0 {
		op.ID, op.Path = "", d.path
	}
	sent := d.text
	c.commit(ctx, []api.Op{op}, [][]byte{body}, d.adds, func(a *Attempt) {
		if a.Result != nil && a.Result.Results[0].Outcome == api.Applied && a.Result.Results[0].Entry.ID == d.id && slices.Equal(sent, d.text) {
			d.base, d.dirty, d.adds = a.Result.Results[0].Entry.Rev, false, nil
			return
		}
		c.docs = slices.DeleteFunc(c.docs, func(o *doc) bool { return o == d })
	})
}

func (c *client) fresh() ([]byte, []string) {
	var l []string
	for range 6 {
		l = append(l, c.line())
	}
	return text(l), l
}

func (c *client) create(ctx context.Context) {
	body, adds := c.fresh()
	op := api.Op{Kind: api.OpPut, Path: c.somewhere(), OnConflict: c.policy(), Exec: c.rng.IntN(4) == 0, Content: &api.Content{Size: int64(len(body)), Inline: body}}
	c.commit(ctx, []api.Op{op}, [][]byte{body}, adds, nil)
}

func (c *client) mkdir(ctx context.Context) {
	folder, _ := names.Split(c.somewhere())
	if folder != "" {
		c.commit(ctx, []api.Op{{Kind: api.OpMkdir, Path: folder}}, [][]byte{nil}, nil, nil)
	}
}

func (c *client) move(ctx context.Context) {
	from, to := c.somewhere(), c.somewhere()
	if c.rng.IntN(5) == 0 {
		from, _ = names.Split(from)
		to, _ = names.Split(to)
		to += "/moved"
	}
	e, ok := c.stat(ctx, from)
	if from == "" || from == "team" || !ok {
		return
	}
	op := api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: strings.TrimPrefix(to, "/")}
	if c.rng.IntN(3) == 0 {
		op.Path = from
	}
	c.commit(ctx, []api.Op{op}, [][]byte{nil}, nil, nil)
}

func (c *client) remove(ctx context.Context) {
	if e, ok := c.stat(ctx, c.somewhere()); ok && e.Kind == api.File {
		c.commit(ctx, []api.Op{{Kind: api.OpDelete, ID: e.ID, Base: e.Rev}}, [][]byte{nil}, nil, nil)
	}
}

func (c *client) removeFolder(ctx context.Context) {
	folder, _ := names.Split(c.somewhere())
	if folder == "" || folder == "team" {
		return
	}
	seen := c.after
	if c.rng.IntN(2) == 0 {
		start := c.rec.now()
		info, err := c.d.Info(ctx)
		if err != nil {
			return
		}
		c.rec.saw(start, info.Seq)
		seen = info.Seq
	}
	if e, ok := c.stat(ctx, folder); ok {
		c.commit(ctx, []api.Op{{Kind: api.OpDelete, ID: e.ID, Base: seen}}, [][]byte{nil}, nil, nil)
	}
}

func (c *client) restore(ctx context.Context) {
	h, err := c.d.History(ctx, api.HistoryOptions{Limit: 40})
	if err != nil || len(h.Changes) == 0 {
		return
	}
	old := h.Changes[c.rng.IntN(len(h.Changes))]
	if old.Entry.Path == "team" {
		return
	}
	op := api.Op{Kind: api.OpRestore, ID: old.Entry.ID, Base: old.Entry.Rev}
	if e, err := c.d.StatID(ctx, old.Entry.ID); err == nil {
		op.Base = e.Rev
		if e.Kind != api.File || old.Entry.Deleted {
			return
		}
		op.RestoreRev = old.Entry.Rev
	} else if c.rng.IntN(3) == 0 {
		op.To = c.somewhere()
	}
	c.commit(ctx, []api.Op{op}, [][]byte{nil}, nil, nil)
}

// several makes one commit of a new file, an edit and a move.
func (c *client) several(ctx context.Context) {
	body, adds := c.fresh()
	ops := []api.Op{{Kind: api.OpPut, Path: c.somewhere() + fmt.Sprintf(".%s-%d", c.name, c.count), Content: &api.Content{Size: int64(len(body)), Inline: body}}}
	bodies := [][]byte{body}
	if e, ok := c.stat(ctx, c.somewhere()); ok && e.Kind == api.File {
		more, new := c.fresh()
		ops = append(ops, api.Op{Kind: api.OpPut, ID: e.ID, Base: e.Rev, OnConflict: c.policy(), Content: &api.Content{Size: int64(len(more)), Inline: more}})
		bodies, adds = append(bodies, more), append(adds, new...)
	}
	if e, ok := c.stat(ctx, c.somewhere()); ok && e.Kind == api.File && (len(ops) == 1 || e.ID != ops[1].ID) {
		ops = append(ops, api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: c.somewhere()})
		bodies = append(bodies, nil)
	}
	c.commit(ctx, ops, bodies, adds, nil)
}

// large writes a file that has to travel as blocks.
func (c *client) large(ctx context.Context) {
	body := make([]byte, c.blob+c.rng.IntN(1000))
	for i := range body {
		body[i] = byte(c.rng.Uint32())
	}
	body[0] = 0
	hashes, _ := blocksOf(body)
	p := c.somewhere()
	op := api.Op{Kind: api.OpPut, Path: p, OnConflict: api.Copy, Content: &api.Content{Size: int64(len(body)), Blocks: hashes}}
	if e, ok := c.stat(ctx, p); ok {
		op.Base = e.Rev
	}
	c.commit(ctx, []api.Op{op}, [][]byte{body}, nil, nil)
}

func (c *client) commit(ctx context.Context, ops []api.Op, bodies [][]byte, adds []string, then func(*Attempt)) {
	c.count++
	key := fmt.Sprintf("%s-%d", c.name, c.count)
	a := &Attempt{
		Client: c.name, Prefix: c.grant.Prefix, Bodies: bodies, Adds: adds,
		Req: api.CommitRequest{Key: key, Message: key, Session: "session " + c.name, Ops: ops},
	}
	c.rec.begin(a)
	if ops[0].Kind == api.OpDelete && c.rng.IntN(2) == 0 {
		a.Req.Deletes = api.GuardHold
	}
	c.pending, c.held, c.then = a, false, func() {
		if then != nil {
			then(a)
		}
	}
	c.send(ctx)
}

// send tries the pending commit once.
func (c *client) send(ctx context.Context) {
	a := c.pending
	for i, body := range a.Bodies {
		if body == nil || a.Req.Ops[i].Content.Blocks == nil {
			continue
		}
		hashes, blocks := blocksOf(body)
		missing, err := c.d.MissingBlocks(ctx, hashes)
		for n, hash := range hashes {
			if err == nil && slices.Contains(missing, hash) {
				err = c.d.PutBlock(ctx, hash, blocks[n])
			}
		}
		if err != nil {
			c.heard(a, nil, err)
			return
		}
	}
	result, err := c.d.Commit(ctx, a.Req)
	c.heard(a, &result, err)
}

func (c *client) heard(a *Attempt, result *api.CommitResult, err error) {
	var refusal *api.Error
	switch {
	case err == nil:
		if len(result.Results) != len(a.Req.Ops) {
			c.rec.complain("%s got %d results for %d ops", a.Req.Key, len(result.Results), len(a.Req.Ops))
			return
		}
		a.Result = result
	case api.CodeOf(err) == api.CodeHeld:
		c.held, a.Held = true, true
		c.rec.note("%s %s: held", c.name, a.Req.Key)
		return
	case lostTouch(err) || api.CodeOf(err) == api.CodeMissing:
		c.rec.note("%s %s: no answer", c.name, a.Req.Key)
		return
	case errors.As(err, &refusal):
		a.Refusal = refusal
		switch refusal.Code {
		case api.CodeKeyReused, api.CodeInvalid, api.CodeBadName:
			if !strings.Contains(refusal.Message, "into itself") {
				c.rec.complain("%s was refused: %v", a.Req.Key, refusal)
			}
		}
	}
	a.End = c.rec.now()
	if a.Result != nil {
		c.rec.note("%s %s: %s %s at %d", c.name, a.Req.Key, a.Req.Ops[0].Kind, a.Result.Results[0].Outcome, a.Result.Seq)
	} else {
		c.rec.note("%s %s: %s %s", c.name, a.Req.Key, a.Req.Ops[0].Kind, a.Refusal.Code)
	}
	then := c.then
	c.pending, c.then = nil, nil
	then()
}

// decide lets a person approve or refuse one held delete.
func (c *client) decide(ctx context.Context) {
	if !c.checkReview(ctx) {
		return
	}
	holds, err := c.d.Holds(ctx)
	if err != nil || len(holds) == 0 {
		return
	}
	hold, approve := holds[0], c.rng.IntN(3) > 0
	var shown api.HeldDetail
	if approve {
		shown, err = c.d.Held(ctx, hold.ID)
		if err == nil && shown.Hold.ID == hold.ID && shown.Mark != "" {
			c.rec.review(shown)
		}
	}
	var result api.HoldResult
	if err == nil {
		result, err = c.d.SettleHold(ctx, hold.ID, approve, shown.Mark)
		// A save during review can change what a yes would delete. Verify the
		// change and leave the new decision to the next visit.
		if approve && api.CodeOf(err) == api.CodeStale && result == (api.HoldResult{}) &&
			shown.Hold.ID == hold.ID && shown.Mark != "" {
			c.review = &reviewCheck{hold.ID, shown.Mark}
			c.checkReview(ctx)
			return
		}
	}
	if err != nil {
		code := api.CodeOf(err)
		if !lostTouch(err) && code != api.CodeNotFound && code != api.CodeFull {
			c.rec.complain("%s could not settle %s: %v", c.name, hold.ID, err)
		}
		c.rec.note("%s could not settle %s: %s", c.name, hold.ID, code)
		return
	}
	c.rec.note("%s settles %d held commits: approve %v, %d applied", c.name, hold.Commits, approve, result.Applied)
}

// Showing what a yes would do needs a working disk and connection. If a
// fault interrupts that read, retry just the read before any more decisions.
func (c *client) checkReview(ctx context.Context) bool {
	check := c.review
	if check == nil {
		return true
	}
	now, err := c.d.Held(ctx, check.id)
	if err != nil && (lostTouch(err) || api.CodeOf(err) == api.CodeFull) {
		c.rec.note("%s: checking stale approval of %s interrupted: %v", c.name, check.id, err)
		return false
	}
	c.review = nil
	if err != nil {
		c.rec.complain("%s could not verify stale approval of %s: %v", c.name, check.id, err)
	} else if now.Hold.ID != check.id || now.Mark == "" || now.Mark == check.mark {
		c.rec.complain("%s: stale approval of %s without a changed preview", c.name, check.id)
	} else {
		c.rec.note("%s: %s changed before approval, still held", c.name, check.id)
	}
	return true
}

// lostTouch reports an error after which the client cannot know what the server did.
func lostTouch(err error) bool {
	var refusal *api.Error
	if !errors.As(err, &refusal) {
		return true
	}
	switch refusal.Code {
	case api.CodeUnavailable, api.CodeInternal, api.CodeRateLimited:
		return true
	}
	return false
}

// sync follows the change feed by one page.
func (c *client) sync(ctx context.Context) bool {
	p := page{client: c.name, prefix: c.grant.Prefix, start: c.rec.now(), after: c.after}
	limit := 1 + c.rng.IntN(30)
	got, err := c.d.Changes(ctx, c.after, limit)
	if err != nil {
		return false
	}
	p.got = got
	next := maps.Clone(c.replica)
	for rest := got.Changes; len(rest) > 0; {
		n := 1
		for n < len(rest) && rest[n].Seq == rest[0].Seq {
			n++
		}
		if !c.follow(ctx, next, rest[:n]) {
			return false
		}
		rest = rest[n:]
	}
	c.rec.paged(p)
	c.replica, c.after = next, got.Next
	return !got.More
}

func below(local map[string]api.Entry, root string) []string {
	var all []string
	for p := range local {
		if names.Within(p, root) {
			all = append(all, p)
		}
	}
	return all
}

// follow applies one commit to a local copy the way a sync client has to.
func (c *client) follow(ctx context.Context, local map[string]api.Entry, commit []api.Change) bool {
	back := map[string]bool{}
	for _, ch := range commit {
		e := ch.Entry
		switch ch.Kind {
		case api.OpDelete:
			for _, p := range below(local, e.Path) {
				delete(local, p)
			}
			delete(back, e.ID)
		case api.OpMove:
			moved := map[string]api.Entry{}
			for _, p := range below(local, ch.From) {
				old := local[p]
				old.Path = e.Path + strings.TrimPrefix(p, ch.From)
				moved[old.Path] = old
				delete(local, p)
			}
			maps.Copy(local, moved)
			local[e.Path] = e
		default:
			local[e.Path] = e
			if ch.Kind == api.OpRestore && e.Kind == api.Folder {
				back[e.ID] = true
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(back)) {
		for p, e := range local {
			if e.ID != id {
				continue
			}
			all, err := list(ctx, c.d, api.ListOptions{Folder: p, Recursive: true, AsOf: commit[0].Seq})
			if err != nil {
				if !lostTouch(err) {
					c.rec.complain("%s cannot list %s as of %d after it came back: %v", c.name, p, commit[0].Seq, err)
				}
				return false
			}
			for _, e := range all {
				local[e.Path] = e
			}
			break
		}
	}
	return true
}

// settle finishes everything the client still has to do once the faults are over.
func (c *client) settle(ctx context.Context) error {
	c.offline = false
	for range 1000 {
		if err := ctx.Err(); err != nil {
			return err
		}
		if c.pending != nil {
			if c.held {
				c.person.decide(ctx)
			}
			c.send(ctx)
		} else if slices.ContainsFunc(c.docs, func(d *doc) bool { return d.dirty }) {
			c.save(ctx)
		} else {
			return nil
		}
	}
	return fmt.Errorf("%s still has unsent work", c.name)
}

// converge follows the feed to its end and compares the local copy with a listing.
func (c *client) converge(ctx context.Context) error {
	if !c.checkReview(ctx) {
		c.rec.complain("%s could not verify stale approval of %s after recovery", c.name, c.review.id)
	}
	for i := 0; !c.sync(ctx); i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if i > 100000 {
			return fmt.Errorf("%s never reached the end of the feed", c.name)
		}
	}
	entries, err := list(ctx, c.d, api.ListOptions{Recursive: true})
	if err != nil {
		return err
	}
	for _, e := range entries {
		mine, ok := c.replica[e.Path]
		if !ok || mine.ID != e.ID || mine.Rev != e.Rev || mine.CID != e.CID {
			c.rec.complain("%s followed the feed but has %s at rev %d, the drive has rev %d", c.name, e.Path, mine.Rev, e.Rev)
		}
	}
	if len(entries) != len(c.replica) {
		c.rec.complain("%s followed the feed and has %d entries, the drive has %d", c.name, len(c.replica), len(entries))
	}
	return nil
}
