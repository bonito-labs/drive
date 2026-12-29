package apitest

import (
	"context"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// Tokens is a server for RunTokens: the account of a person with one drive, the
// id of the drive, and how to sign in with a secret.
type Tokens struct {
	Owner  api.Account
	Drive  string
	SignIn func(t *testing.T, secret string) api.Account
}

// RunTokens checks when tokens end and who may change that.
func RunTokens(t *testing.T, fresh func(t *testing.T) Tokens) {
	s := fresh(t)
	ctx, owner := t.Context(), s.Owner
	create := func(a api.Account, label string, kind api.TokenKind, ttl time.Duration) (api.Account, api.TokenInfo) {
		t.Helper()
		made, err := a.CreateToken(ctx, api.TokenRequest{Label: label, Kind: kind, TTL: ttl, Grants: []api.Grant{{Drive: s.Drive, Write: true}}})
		if err != nil {
			t.Fatal(err)
		}
		return s.SignIn(t, made.Secret), made.Info
	}
	// left checks how long a token that signs in has from now; 0 is for ever.
	left := func(a api.Account, want time.Duration) {
		t.Helper()
		me, err := a.Me(ctx)
		if err != nil {
			t.Fatal(err)
		}
		lasts(t, me.Token.Expires, want)
	}
	extend := func(a api.Account, id string, ttl, want time.Duration) {
		t.Helper()
		info, err := a.ExtendToken(context.WithoutCancel(ctx), id, ttl)
		if err != nil {
			t.Fatal(err)
		}
		if info.ID != id || len(info.Grants) != 1 {
			t.Fatalf("extending answered %+v", info)
		}
		lasts(t, info.Expires, want)
	}
	refused := func(a api.Account, id string, ttl time.Duration, code api.Code) {
		t.Helper()
		if _, err := a.ExtendToken(ctx, id, ttl); err == nil || api.CodeOf(err) != code {
			t.Fatalf("extending %s by %s: got %v, want %s", id, ttl, err, code)
		}
	}
	const day = 24 * time.Hour

	agent, info := create(owner, "agent", api.AgentToken, time.Hour)
	extend(owner, info.ID, 30*day, 30*day)
	left(agent, 30*day) // the same secret
	extend(owner, info.ID, 2*time.Hour, 2*time.Hour)
	extend(owner, info.ID, 0, 0)
	left(agent, 0)
	refused(owner, info.ID, -time.Second, api.CodeInvalid)

	_, box := create(owner, "box", api.SandboxToken, time.Hour)
	extend(owner, box.ID, 2*day, 2*day)
	refused(owner, box.ID, 0, api.CodeInvalid)
	refused(owner, box.ID, 8*day, api.CodeInvalid)

	extend(owner, info.ID, 10*time.Hour, 10*time.Hour)
	child, childInfo := create(agent, "child", api.AgentToken, time.Hour)
	grandchild, grandInfo := create(child, "grandchild", api.AgentToken, time.Hour)
	_, other := create(owner, "other", api.AgentToken, time.Hour)
	refused(agent, info.ID, 20*time.Hour, api.CodeForbidden)
	refused(agent, info.ID, time.Minute, api.CodeForbidden)
	refused(child, info.ID, time.Hour, api.CodeForbidden)
	refused(child, childInfo.ID, time.Hour, api.CodeForbidden)
	refused(agent, other.ID, time.Hour, api.CodeNotFound)
	refused(child, other.ID, time.Hour, api.CodeNotFound)
	extend(agent, childInfo.ID, 5*time.Hour, 5*time.Hour)
	extend(agent, childInfo.ID, 30*day, 10*time.Hour) // no more than the agent has
	extend(agent, childInfo.ID, 0, 10*time.Hour)
	extend(child, grandInfo.ID, 0, 10*time.Hour)
	extend(owner, childInfo.ID, 3*time.Hour, 3*time.Hour)
	left(grandchild, 3*time.Hour) // what it made does not outlast it
	extend(agent, grandInfo.ID, 0, 3*time.Hour)
	extend(owner, info.ID, time.Hour, time.Hour)
	left(child, time.Hour)
	left(grandchild, time.Hour)

	short, err := owner.CreateToken(ctx, api.TokenRequest{Label: "gone", Kind: api.AgentToken, TTL: time.Nanosecond})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	refused(owner, short.Info.ID, time.Hour, api.CodeNotFound)
	if _, err := owner.RevokeToken(ctx, info.ID); err != nil {
		t.Fatal(err)
	}
	refused(owner, info.ID, time.Hour, api.CodeNotFound)
	refused(owner, childInfo.ID, time.Hour, api.CodeNotFound)
	refused(owner, "tok_none", time.Hour, api.CodeNotFound)
}

func lasts(t *testing.T, end *time.Time, want time.Duration) {
	t.Helper()
	switch {
	case want == 0 && end != nil:
		t.Fatalf("it ends at %v, want never", end)
	case want != 0 && end == nil:
		t.Fatalf("it never ends, want %s", want)
	case want != 0 && time.Until(*end).Round(10*time.Minute) != want:
		t.Fatalf("it ends in %s, want %s", time.Until(*end), want)
	}
}
