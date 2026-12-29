package apitest

import (
	"context"
	"crypto/rand"
	"net/url"
	"slices"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

var _ api.Links = (*view)(nil)

// memLink is a link and who made it: Mem has no tokens, so the actor stands for one.
type memLink struct {
	api.Link
	by api.Actor
}

func (v *view) mayRevoke(l memLink) bool {
	who := v.grant.Actor
	return l.by == who || v.grant.Prefix == "" && (who.Kind == "" || who.Kind == api.DeviceToken)
}

func (v *view) CreateLink(_ context.Context, req api.LinkRequest) (api.Link, error) {
	life, err := req.Life()
	if err != nil {
		return api.Link{}, err
	}
	if req.Path != "" {
		if req.Path, err = names.Clean(req.Path); err != nil {
			return api.Link{}, err
		}
	} else if req.ID == "" {
		return api.Link{}, api.Errorf(api.CodeInvalid, "Name the file by id or by path.")
	}
	m := v.m
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.at(m.seq)
	id := req.ID
	if id == "" {
		n, ok := t.find(req.Path)
		if !ok || !v.sees(req.Path) {
			return api.Link{}, notFound()
		}
		id = n.entry.ID
	}
	p, there := t.path(id)
	if !there {
		return api.Link{}, notFound()
	}
	n, err := v.revision(id, req.Rev)
	if err != nil {
		return api.Link{}, err
	}
	if n.entry.Kind != api.File {
		return api.Link{}, api.Errorf(api.CodeInvalid, "%s is a folder. A link gives one file.", p)
	}
	if k := v.grant.Actor.Kind; k == api.AgentToken || k == api.SandboxToken {
		return api.Link{}, api.Errorf(api.CodeForbidden, "A link lets anyone read a file without a token, so only a person can make one. Ask them to run bonito link, or to make it in the console.")
	}
	if req.ID != "" && req.Path != "" && req.Path != p {
		return api.Link{}, api.Errorf(api.CodeStale, "%s is now at %s. Look at it again.", req.Path, p)
	}
	now, live := m.now().UTC(), 0
	for _, l := range m.links {
		if l.by == v.grant.Actor && l.Expires.After(now) {
			live++
		}
	}
	if live >= api.MaxLinks {
		return api.Link{}, api.Errorf(api.CodeInvalid, "This access has %d links already. Revoke some with bonito link revoke, or wait for them to end.", live)
	}
	secret := rand.Text()
	l := api.Link{ID: api.LinkID(secret), Drive: "drv_mem", Entry: id, Rev: req.Rev, Created: now, Expires: now.Add(life), By: v.grant.Actor}
	m.links = append(m.links, memLink{l, v.grant.Actor})
	_, name := names.Split(p)
	l.Path, l.URL = p, "/l/"+secret+"/"+url.PathEscape(name)
	return l, nil
}

func (v *view) Links(context.Context) ([]api.Link, error) {
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	t, now := v.m.at(v.m.seq), v.m.now()
	links := []api.Link{}
	for _, l := range v.m.links {
		if !v.mayRevoke(l) || !l.Expires.After(now) {
			continue
		}
		if p := t.last(l.Entry); v.sees(p) {
			l.Path = p
		}
		links = append(links, l.Link)
	}
	return links, nil
}

func (v *view) RevokeLink(_ context.Context, id string) error {
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	i := slices.IndexFunc(v.m.links, func(l memLink) bool { return l.ID == id && v.mayRevoke(l) })
	if i < 0 {
		return api.Errorf(api.CodeNotFound, "There is no such link here. bonito link list shows them.")
	}
	v.m.links = slices.Delete(v.m.links, i, i+1)
	return nil
}
