package apitest

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/rules"
)

func (v *view) Rules(context.Context) (api.Rules, error) {
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	return api.Rules{Rev: v.m.rules.Rev, Rules: rules.Within(v.m.rules.Rules, v.grant.Prefix), Always: rules.Always(v.m.shared()), Shared: v.m.shared()}, nil
}

func (m *Mem) shared() bool { return len(m.people) > 1 }

func (v *view) SetRules(_ context.Context, list api.Rules) (api.Rules, error) {
	checked := append([]api.Rule{}, list.Rules...)
	for i := range checked {
		if err := rules.Check(&checked[i]); err != nil {
			return api.Rules{}, err
		}
	}
	if _, err := rules.Compile(checked, false); err != nil {
		return api.Rules{}, err
	}
	if !v.person() || v.grant.ReadOnly || !v.grant.Owner {
		return api.Rules{}, api.Errorf(api.CodeForbidden, "Only an owner of this drive can change its rules, on a computer they signed in on.")
	}
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	if v.m.rules.Rev != list.Rev {
		return api.Rules{}, api.Errorf(api.CodeStale, "The rules changed since you read them. Read them again, then redo your change.")
	}
	v.m.rules = api.Rules{Rev: list.Rev + 1, Rules: checked}
	return api.Rules{Rev: list.Rev + 1, Rules: checked, Always: rules.Always(v.m.shared()), Shared: v.m.shared()}, nil
}

// judge compares the whole drive before and after the commit.
func (v *view) judge(c *commit, key commitKey, req api.CommitRequest, results []api.OpResult) error {
	m := v.m
	if m.settlesRule {
		return c.movesWhatWasSeen()
	}
	set, err := rules.Compile(m.rules.Rules, m.shared())
	if err != nil || m.settling != 0 {
		return err
	}
	kind := v.grant.Actor.Kind
	if kind == "" {
		kind = api.DeviceToken
	}
	verdict := &rules.Verdict{}
	decide := func(file string, act api.Act, path string, appends func() (bool, error)) {
		r, _ := set.Decide(kind, act, path, appends)
		if r != nil && v.grant.Prefix != "" {
			here := *r
			here.Where, r = nil, &here
		}
		verdict.Add(r, act, path, file)
	}
	ids := maps.Clone(c.before.nodes)
	maps.Copy(ids, c.tree.nodes)
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		old, n := c.before.nodes[id], c.tree.nodes[id]
		was, before := c.before.path(id)
		is, after := c.tree.path(id)
		file := id
		if n.entry.Kind == api.Folder || old.entry.Kind == api.Folder {
			file = ""
		}
		switch {
		case before && (!after || was != is):
			decide(file, api.ActDelete, was, nil)
			if after {
				decide(file, api.ActCreate, is, nil)
			}
		case after && !before:
			decide(file, api.ActCreate, is, nil)
		case after && n.entry.Kind == api.File && (old.entry.CID != n.entry.CID || old.entry.Exec != n.entry.Exec):
			decide(file, api.ActEdit, is, func() (bool, error) {
				return old.entry.Exec == n.entry.Exec && bytes.HasPrefix(c.contentOf(n), c.contentOf(old)), nil
			})
		}
	}
	switch verdict.Effect() {
	case api.RuleAllow:
		return nil
	case api.RuleRefuse:
		return verdict.Refusal()
	}
	if req.SplitRuleHold && rules.SeparateFiles(req, results) {
		return api.RetryEach()
	}
	for _, h := range m.holds {
		if h.Reason != api.HeldByRule || h.commits[0].view.grant.Actor != v.grant.Actor {
			continue
		}
		if same := h.repeats(req); same >= 0 {
			h.commits = append(h.commits, heldCommit{v, key, heldRequest(req), same, 0})
			return verdict.Held(h.ID)
		}
	}
	m.nextID++
	h := &hold{Hold: api.Hold{
		ID: fmt.Sprintf("hold_%d", m.nextID), Actor: c.actor, Message: c.message, Created: c.now, Commits: 1,
		Reason: api.HeldByRule, Rule: verdict.Rule, Files: verdict.Files, Paths: verdict.Paths,
	}, commits: []heldCommit{{v, key, heldRequest(req), -1, m.seq}}, verdict: verdict}
	m.holds = append(m.holds, h)
	return verdict.Held(h.ID)
}

// movesWhatWasSeen refuses an approved commit that takes to another place what
// changed since it was set aside: the person who approved was not shown it.
func (c *commit) movesWhatWasSeen() error {
	for id, n := range c.before.nodes {
		was, before := c.before.path(id)
		is, after := c.tree.path(id)
		if !before || !after || was == is {
			continue
		}
		if n.entry.Rev > c.m.seen || n.entry.Kind == api.Folder && c.changedInside(id, c.m.seen) {
			return c.stale(n)
		}
	}
	return nil
}

func (c *commit) contentOf(n node) []byte {
	var all []byte
	for _, hash := range n.blocks {
		if data, ok := c.blocks[hash]; ok {
			all = append(all, data...)
		} else {
			all = append(all, c.m.blocks[hash]...)
		}
	}
	return all
}

func (v *view) Held(_ context.Context, id string) (api.HeldDetail, error) {
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	for i, h := range v.m.holds {
		if h.ID != id || !v.person() && h.commits[0].view.grant.Actor != v.grant.Actor {
			continue
		}
		list := []api.HeldCommit{}
		for _, c := range h.commits {
			if c.same < 0 {
				actor := c.view.grant.Actor
				actor.Session = c.req.Session
				ops := api.Asked(c.req.Ops)
				ownOpData(ops)
				list = append(list, api.HeldCommit{Actor: actor, Message: c.req.Message, Ops: ops})
			}
		}
		detail := api.HeldDetail{Hold: h.shown(), Commits: list}
		if v.person() && !v.grant.ReadOnly {
			before := v.m.saved()
			would, mark, goes := v.carryOut(i, true, &detail)
			v.m.back(before)
			detail.Shows(mark, would, goes)
		}
		return detail, nil
	}
	return api.HeldDetail{}, api.Errorf(api.CodeNotFound, "Nothing with that id is waiting. Someone may have decided it already.")
}

// waits reports whether a block is in something that this caller may decide about.
func (v *view) waits(hash string) bool {
	return v.person() && slices.ContainsFunc(v.m.holds, func(h *hold) bool {
		return slices.ContainsFunc(h.commits, func(c heldCommit) bool {
			return slices.ContainsFunc(c.req.Ops, func(op api.Op) bool { return op.Content != nil && slices.Contains(op.Content.Blocks, hash) })
		})
	})
}
