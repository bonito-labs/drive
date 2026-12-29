package apitest

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// RunLinks checks an implementation of api.Links, which the drives that fresh
// opens must have. What a link gives when it is followed is for the server to test.
func RunLinks(t *testing.T, fresh func(t *testing.T) Open) {
	for _, c := range []struct {
		name string
		run  func(h *harness)
	}{
		{"MakeListRevoke", makeListRevoke},
		{"WhatCanBeLinked", whatCanBeLinked},
		{"WhoSeesLinks", whoSeesLinks},
		{"AgentsMakeNone", agentsMakeNone},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			open := fresh(t)
			h := &harness{T: t, ctx: ctx, open: open}
			h.Drive = open(t, Grant{Actor: ada})
			c.run(h)
		})
	}
}

func (h *harness) links() api.Links { return h.Drive.(api.Links) }

func (h *harness) link(req api.LinkRequest) api.Link {
	h.Helper()
	l, err := h.links().CreateLink(h.ctx, req)
	h.want(err, nil)
	return l
}

func (h *harness) listed() []api.Link {
	h.Helper()
	all, err := h.links().Links(h.ctx)
	h.want(err, nil)
	return all
}

func (h *harness) ids() []string {
	ids := []string{}
	for _, l := range h.listed() {
		ids = append(ids, l.ID)
	}
	return ids
}

func makeListRevoke(h *harness) {
	const name = "a #1?.txt"
	e := h.write("docs/"+name, "one")
	l := h.link(api.LinkRequest{Path: "docs/" + name})
	h.want([]any{l.Entry, l.Path, l.Rev, l.By.User, l.Expires.Sub(l.Created)}, []any{e.ID, "docs/" + name, int64(0), ada.User, api.LinkTTL})
	_, rest, _ := strings.Cut(l.URL, "/l/")
	secret, last, _ := strings.Cut(rest, "/")
	if len(secret) < 26 || last != url.PathEscape(name) || api.LinkID(secret) != l.ID {
		h.Fatalf("link %q with id %s", l.URL, l.ID)
	}
	fixed := h.link(api.LinkRequest{ID: e.ID, Rev: e.Rev, TTL: 2 * api.MinLinkTTL})
	h.want([]any{fixed.Rev, fixed.Expires.Sub(fixed.Created)}, []any{e.Rev, 2 * api.MinLinkTTL})
	if fixed.ID == l.ID || fixed.URL == l.URL {
		h.Fatal("two links share a secret")
	}

	h.must(api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: "later/new.txt"})
	all := h.listed()
	h.want(len(all), 2)
	for _, got := range all {
		h.want([]any{got.Path, got.URL, got.Drive}, []any{"later/new.txt", "", l.Drive})
	}

	h.want(h.links().RevokeLink(h.ctx, l.ID), nil)
	h.want(h.ids(), []string{fixed.ID})
	h.code(h.links().RevokeLink(h.ctx, l.ID), api.CodeNotFound)
}

func whatCanBeLinked(h *harness) {
	e := h.write("docs/a.txt", "one")
	gone := h.write("gone.txt", "was here")
	h.must(api.Op{Kind: api.OpDelete, ID: gone.ID, Base: gone.Rev})
	for _, c := range []struct {
		req  api.LinkRequest
		code api.Code
	}{
		{api.LinkRequest{}, api.CodeInvalid},
		{api.LinkRequest{Path: "docs"}, api.CodeInvalid},
		{api.LinkRequest{Path: "docs/none.txt"}, api.CodeNotFound},
		{api.LinkRequest{ID: gone.ID}, api.CodeNotFound},
		{api.LinkRequest{ID: gone.ID, Rev: gone.Rev}, api.CodeNotFound},
		{api.LinkRequest{Path: "docs/a.txt", Rev: e.Rev + 100}, api.CodeNotFound},
		{api.LinkRequest{Path: "docs/a.txt", Rev: -1}, api.CodeInvalid},
		{api.LinkRequest{Path: "docs/a.txt", TTL: api.MinLinkTTL - time.Second}, api.CodeInvalid},
		{api.LinkRequest{Path: "docs/a.txt", TTL: api.MaxLinkTTL + time.Second}, api.CodeInvalid},
		{api.LinkRequest{Path: "docs/a.txt", TTL: -time.Hour}, api.CodeInvalid},
		{api.LinkRequest{ID: e.ID, Path: "docs/b.txt"}, api.CodeStale},
	} {
		_, err := h.links().CreateLink(h.ctx, c.req)
		if api.CodeOf(err) != c.code || err == nil {
			h.Errorf("%+v: %v, want %s", c.req, err, c.code)
		}
	}
	h.want(h.ids(), []string{})
	h.link(api.LinkRequest{Path: "docs/a.txt", TTL: api.MaxLinkTTL})
}

func agentsMakeNone(h *harness) {
	h.write("a.txt", "a")
	sandbox := bob
	sandbox.Kind, sandbox.Label = api.SandboxToken, "sandbox"
	for _, who := range []api.Actor{bob, sandbox} {
		for _, readOnly := range []bool{true, false} {
			agent := h.as(Grant{Actor: who, ReadOnly: readOnly})
			_, err := agent.links().CreateLink(agent.ctx, api.LinkRequest{Path: "a.txt"})
			agent.code(err, api.CodeForbidden)
			agent.want(agent.ids(), []string{})
		}
	}
}

func whoSeesLinks(h *harness) {
	private := h.write("private/key.txt", "secret")
	h.write("shared/a.txt", "open")
	b := h.as(Grant{Actor: bob, Prefix: "shared"})
	for _, req := range []api.LinkRequest{{Path: "private/key.txt"}, {ID: private.ID}, {ID: private.ID, Rev: private.Rev}} {
		_, err := b.links().CreateLink(b.ctx, req)
		b.code(err, api.CodeNotFound)
	}
	person := bob
	person.Kind = api.DeviceToken
	c := h.as(Grant{Actor: person})
	mine, theirs := h.link(api.LinkRequest{Path: "private/key.txt"}), c.link(api.LinkRequest{Path: "shared/a.txt"})
	b.want(b.ids(), []string{})
	b.code(b.links().RevokeLink(b.ctx, theirs.ID), api.CodeNotFound)
	h.want(len(h.listed()), 2)
	h.want(h.links().RevokeLink(h.ctx, theirs.ID), nil)
	c.want(c.ids(), []string{mine.ID})
}
