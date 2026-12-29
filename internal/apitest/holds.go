package apitest

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/rules"
)

type hold struct {
	api.Hold
	commits []heldCommit
	counted map[string]bool // ids of the files that wait
	verdict *rules.Verdict  // when a rule holds it
	closed  bool            // a person was shown less, so what comes now waits apart
}

type heldCommit struct {
	view *view
	key  commitKey
	req  api.CommitRequest
	same int   // index of the earlier one that this repeats, or -1
	seen int64 // seq when it was set aside
}

// heldRequest keeps the request and its hash independent of the caller's buffers.
// commitLocked has already copied the operations.
func heldRequest(req api.CommitRequest) api.CommitRequest {
	req.Reads = slices.Clone(req.Reads)
	req.Undoes = slices.Clone(req.Undoes)
	req.SharedUndo = maps.Clone(req.SharedUndo)
	if req.Past != nil {
		req.Past = new(*req.Past)
	}
	ownOpData(req.Ops)
	return req
}

// The slice was copied, but its file bytes and timestamps still belong to the sender.
func ownOpData(ops []api.Op) {
	for i, op := range ops {
		if op.ModTime != nil {
			ops[i].ModTime = new(*op.ModTime)
		}
		if op.Content != nil {
			content := *op.Content
			content.Inline = slices.Clone(content.Inline)
			content.Blocks = slices.Clone(content.Blocks)
			ops[i].Content = &content
		}
	}
}

// madeFile is a file that a caller made and that nobody else has changed since.
type madeFile struct {
	by  api.Actor
	at  time.Time
	rev int64
}

// madeLately is how long its maker can delete a new file without a person.
const madeLately = time.Hour

// ownDeletes is how many of them a person's device can delete like that in that time.
const ownDeletes = 200

// noteMade runs before the versions of the commit are added. A file whose
// content another one had is a copy, and is not remembered.
func (m *Mem) noteMade(c *commit) {
	for file, f := range m.made { // someone who moves or brings back a folder wants what is in it
		for id := file; f.by != c.grant.Actor && id != api.RootID && id != ""; {
			old := c.before.nodes[id].entry
			if now := c.tree.nodes[id].entry; old.Kind == api.Folder && now.Rev == c.seq && !now.Deleted {
				delete(m.made, file)
				break
			}
			id = old.Parent
		}
	}
	for id, n := range c.tree.nodes {
		if n.entry.Rev != c.seq || n.entry.Kind != api.File {
			continue
		}
		old, known := c.before.nodes[id]
		f, ok := m.made[id]
		switch {
		case known && ok && f.by == c.grant.Actor && f.rev == old.entry.Rev:
			f.rev = c.seq
			m.made[id] = f
		case !known && n.entry.CopyOf == "" && (n.entry.Size == 0 || !m.had(n.entry.CID)):
			if m.made == nil {
				m.made = map[string]madeFile{}
			}
			m.made[id] = madeFile{c.grant.Actor, c.now, c.seq}
		}
	}
}

func (m *Mem) had(cid string) bool {
	for _, versions := range m.versions {
		if slices.ContainsFunc(versions, func(n node) bool { return n.entry.CID == cid }) {
			return true
		}
	}
	return false
}

type deleted struct {
	at    time.Time
	files int
}

// repeats is the earlier commit of the hold that asks for the same, or -1.
func (h *hold) repeats(req api.CommitRequest) int {
	return slices.IndexFunc(h.commits, func(c heldCommit) bool { return reflect.DeepEqual(c.req.Ops, req.Ops) })
}

func (h *hold) shown() api.Hold {
	shown := h.Hold
	shown.Paths = slices.Clone(h.Paths)
	return shown
}

// Settle is a person who answers at once to what waits.
func Settle(ctx context.Context, d api.Drive, id string, approve bool) (api.HoldResult, error) {
	if !approve {
		return d.SettleHold(ctx, id, false, "")
	}
	detail, err := d.Held(ctx, id)
	if err != nil {
		return api.HoldResult{}, err
	}
	return d.SettleHold(ctx, id, true, detail.Mark)
}

// answer is what the one whose commit waits is told.
func (h *hold) answer() error {
	if h.verdict != nil {
		return h.verdict.Held(h.ID)
	}
	return api.Held(h.ID, h.Files)
}

func (m *Mem) holding(key commitKey) (*hold, api.CommitRequest) {
	for _, h := range m.holds {
		for _, c := range h.commits {
			if c.key == key {
				return h, c.req
			}
		}
	}
	return nil, api.CommitRequest{}
}

// A second create can find the file unchanged, or share the first
// request's approval and receive the same applied answer.
func (m *Mem) shareCreates(ops []api.Op, results []api.OpResult, outcome api.Outcome) {
	for i, r := range results {
		op := ops[i]
		if r.Outcome != outcome || op.Kind != api.OpPut || op.ID != "" || op.Base != 0 {
			continue
		}
		versions := m.versions[r.Entry.ID]
		if len(versions) == 1 && versions[0].entry.Rev == r.Entry.Rev && !versions[0].entry.Deleted {
			if m.sharedFiles == nil {
				m.sharedFiles = make(map[string]int64)
			}
			m.sharedFiles[r.Entry.ID] = r.Entry.Rev
		}
	}
}

// guard sets a commit aside when it deletes too much, alone or with what the
// same caller deleted lately. Such a caller keeps being held until a person allows it or time passes.
func (v *view) guard(c *commit, key commitKey, req api.CommitRequest, shared bool) error {
	m, who := v.m, v.grant.Actor
	agent := who.Kind == api.AgentToken || who.Kind == api.SandboxToken
	gone := slices.DeleteFunc(slices.Clone(c.gone), func(e api.Entry) bool {
		f, ok := m.made[e.ID]
		return ok && f.by == who && c.now.Sub(f.at) < madeLately && f.rev == c.before.nodes[e.ID].entry.Rev
	})
	if len(c.gone) == 0 || req.Deletes != api.GuardHold && !agent || m.settling != 0 {
		return nil
	}
	own := len(c.gone) - len(gone)
	lately := slices.DeleteFunc(slices.Clone(m.uncounted[who]), func(d deleted) bool { return c.now.Sub(d.at) >= madeLately })
	if !agent && own > 0 {
		spent := own
		for _, d := range lately {
			spent += d.files
		}
		if spent > ownDeletes {
			gone, own = c.gone, 0
		}
	}
	goAhead := func() {
		if !agent && own > 0 {
			m.uncounted[who] = append(lately, deleted{c.now, own})
		}
	}
	if !shared && len(gone) == 0 {
		goAhead()
		return nil
	}
	recent := slices.DeleteFunc(m.deletes[who], func(d deleted) bool { return c.now.Sub(d.at) > api.HoldWindow })
	files := len(gone)
	for _, d := range recent {
		files += d.files
	}
	i, waits := -1, false
	for n, h := range m.holds {
		if h.Reason != api.HeldDeletes || h.commits[0].view.grant.Actor != who {
			continue
		}
		waits = true
		if same := h.repeats(req); same >= 0 {
			h.commits = append(h.commits, heldCommit{v, key, heldRequest(req), same, 0})
			return api.Held(h.ID, h.Files)
		}
		if !h.closed {
			i = n
		}
	}
	total := files
	for _, n := range c.tree.live() {
		if n.entry.Kind == api.File && v.sees(n.entry.Path) {
			total++
		}
	}
	if !shared && !waits && !api.ManyDeletes(files, total) {
		m.deletes[who] = append(recent, deleted{c.now, len(gone)})
		goAhead()
		return nil
	}
	if i < 0 {
		i = len(m.holds)
		m.nextID++
		m.holds = append(m.holds, &hold{Hold: api.Hold{ID: fmt.Sprintf("hold_%d", m.nextID), Actor: c.actor, Message: c.message, Created: c.now, Reason: api.HeldDeletes}, counted: map[string]bool{}})
	}
	h := m.holds[i]
	h.commits = append(h.commits, heldCommit{v, key, heldRequest(req), -1, m.seq})
	h.Commits++
	for _, f := range c.gone {
		if h.counted[f.ID] {
			continue
		}
		h.counted[f.ID] = true
		h.Files++
		if len(h.Paths) < api.HoldPaths {
			h.Paths = append(h.Paths, f.Path)
		}
	}
	return api.Held(h.ID, h.Files)
}

func (v *view) person() bool {
	kind := v.grant.Actor.Kind
	return v.grant.Prefix == "" && (kind == "" || kind == api.DeviceToken)
}

func (v *view) Holds(context.Context) ([]api.Hold, error) {
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	list := []api.Hold{}
	for _, h := range v.m.holds {
		if v.person() || h.commits[0].view.grant.Actor == v.grant.Actor {
			list = append(list, h.shown())
		}
	}
	return list, nil
}

func (v *view) SettleHold(_ context.Context, id string, approve bool, mark string) (api.HoldResult, error) {
	m := v.m
	m.mu.Lock()
	defer m.mu.Unlock()
	i := slices.IndexFunc(m.holds, func(h *hold) bool { return h.ID == id })
	own := i >= 0 && !approve && m.holds[i].Reason == api.HeldByRule &&
		len(m.holds[i].commits) == 1 && m.holds[i].commits[0].view.grant.Actor == v.grant.Actor
	if (!v.person() || v.grant.ReadOnly) && !own {
		return api.HoldResult{}, api.Errorf(api.CodeForbidden, "Only a person who may change this drive can decide this.")
	}
	if i < 0 {
		return api.HoldResult{}, api.Errorf(api.CodeNotFound, "Nothing with that id is waiting. Someone may have decided it already.")
	}
	if approve && mark == "" {
		return api.HoldResult{}, api.SettledMark(mark, "none")
	}
	h, before := m.holds[i], m.saved()
	result, now, _ := v.carryOut(i, approve, nil)
	if approve {
		if err := api.SettledMark(mark, now); err != nil {
			m.back(before)
			h.closed = true
			return api.HoldResult{}, err
		}
	}
	return result, nil
}

// saved keeps what a commit changes.
func (m *Mem) saved() *Mem {
	return &Mem{
		seq: m.seq, nextID: m.nextID, versions: maps.Clone(m.versions), log: m.log, commits: maps.Clone(m.commits), blocks: maps.Clone(m.blocks),
		keys: maps.Clone(m.keys), holds: slices.Clone(m.holds), deletes: maps.Clone(m.deletes), uncounted: maps.Clone(m.uncounted), made: maps.Clone(m.made),
		sharedFiles: maps.Clone(m.sharedFiles),
	}
}

func (m *Mem) back(to *Mem) {
	m.seq, m.nextID, m.versions, m.log, m.commits, m.blocks = to.seq, to.nextID, to.versions, to.log, to.commits, to.blocks
	m.keys, m.holds, m.deletes, m.uncounted, m.made = to.keys, to.holds, to.deletes, to.uncounted, to.made
	m.sharedFiles = to.sharedFiles
}

// carryOut applies or refuses what waits, and says what that did.
func (v *view) carryOut(i int, approve bool, preview *api.HeldDetail) (result api.HoldResult, mark string, goes []string) {
	m := v.m
	h := m.holds[i]
	m.holds = slices.Delete(slices.Clone(m.holds), i, i+1)
	if h.Reason == api.HeldDeletes && approve {
		delete(m.deletes, h.commits[0].view.grant.Actor)
	}
	m.settling, m.settlesRule, m.kept = max(m.seq, 1), h.Reason == api.HeldByRule, map[string]bool{}
	defer func() { m.settling, m.settlesRule = 0, false }()
	known := m.at(m.seq).nodes
	mark = h.ID
	for n, c := range h.commits {
		if c.same >= 0 {
			done := m.keys[h.commits[c.same].key]
			m.shareCreates(c.req.Ops, done.result.Results, api.Applied)
			done.hash = hashOf(c.req)
			m.keys[c.key] = done
			continue
		}
		var err error
		if approve {
			m.seen = c.seen
			_, err = c.view.commitLocked(c.req)
		} else {
			err = api.Refused(h.Reason, v.grant.Actor.Name)
		}
		done := m.keys[c.key]
		done.hash, done.err = hashOf(c.req), err
		m.keys[c.key] = done
		if preview != nil {
			show := &preview.Commits[result.Applied+result.Stale]
			show.Stale = err != nil
			if err == nil {
				show.Preview(c.req.Ops, done.result)
			}
		}
		switch {
		case !approve:
			continue
		case err != nil:
			result.Stale++
			mark += fmt.Sprintf("; %d refused", n)
			continue
		}
		result.Applied++
		mark += fmt.Sprintf("; %d", n)
		var did []string
		for _, r := range m.did.log {
			e := r.change.Entry
			if preview != nil && r.change.Kind == api.OpDelete && e.Kind == api.Folder {
				preview.AddDeletedFolder(r.before)
			}
			if _, ok := known[e.ID]; !ok {
				e.ID = "new"
			}
			did = append(did, fmt.Sprintf("%s %s %q %q %s %t", r.change.Kind, e.ID, r.before, r.after, e.CID, e.Exec))
		}
		for _, f := range m.did.gone {
			did = append(did, fmt.Sprintf("gone %q %s", f.Path, f.CID))
			goes = append(goes, f.Path)
		}
		slices.Sort(did)
		mark += fmt.Sprint(did)
	}
	slices.Sort(goes)
	result.Files, result.Kept = len(goes), len(m.kept)
	return result, mark, goes
}
