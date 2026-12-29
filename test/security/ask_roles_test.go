package security

import (
	"reflect"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

type askRolesPerson struct {
	role   api.Role
	secret string
	actor  api.Actor
}

func askRolesTeam(r *rig) (owner, editor, viewer askRolesPerson) {
	join := func(name string, role api.Role) askRolesPerson {
		token, id := r.person(name, role)
		return askRolesPerson{role, token.Secret, api.Actor{User: id, Name: name, Label: name + "'s computer", Kind: api.DeviceToken}}
	}
	owner = askRolesPerson{api.Owner, r.owner.Secret, api.Actor{User: r.ownerID, Name: "Olive", Label: "Olive's laptop", Kind: api.DeviceToken}}
	return owner, join("Edda", api.Editor), join("Vera", api.Viewer)
}

func askRolesDrafts(r *rig, p askRolesPerson) api.Drafts {
	return r.account(p.secret).(api.Drafts)
}

func askRolesAsk(r *rig, p askRolesPerson, review api.DraftReview) error {
	return r.account(p.secret).(api.DraftAsker).AskDraft(r.ctx, review.ID, api.AskRequest{Seq: review.Seq, Round: review.Round})
}

// askRolesDraft makes a draft with one new file in it.
func askRolesDraft(r *rig, p askRolesPerson) api.DraftReview {
	draft, err := askRolesDrafts(r, p).CreateDraft(r.ctx, r.drive, api.DraftRequest{Name: "proposal"})
	r.must(err)
	saved := r.write(r.openIn(p.secret, draft.ID), "plan.md", "proposal\n")
	review, err := askRolesDrafts(r, p).ReviewDraft(r.ctx, draft.ID)
	r.must(err)
	if review.Seq != saved.Rev || review.Changes != 1 || review.Creator != p.actor || review.Asked != nil {
		r.failf("new draft: got %+v, want seq %d with one change by %+v and no request", review.Draft, saved.Rev, p.actor)
	}
	return review
}

// askRolesSeen returns the only draft of the drive as p is shown it, and its request.
func askRolesSeen(r *rig, p askRolesPerson, id string) (api.Draft, *api.DraftAsk) {
	review, err := askRolesDrafts(r, p).ReviewDraft(r.ctx, id)
	r.must(err)
	all, err := askRolesDrafts(r, p).Drafts(r.ctx, r.drive)
	r.must(err)
	if len(all) != 1 || !reflect.DeepEqual(all[0], review.Draft) {
		r.failf("%s: list %+v does not match review %+v", p.role, all, review.Draft)
	}
	return review.Draft, review.Asked
}

func askRolesNobodySees(r *rig, when, id string, people ...askRolesPerson) {
	for _, p := range people {
		if _, ask := askRolesSeen(r, p, id); ask != nil {
			r.failf("%s: %s sees request %+v", when, p.role, *ask)
		}
	}
}

// askRolesRequested asks as the creator and checks what those who may accept are shown.
func askRolesRequested(r *rig, creator askRolesPerson, review api.DraftReview, accepters ...askRolesPerson) {
	before := time.Now()
	if err := askRolesAsk(r, creator, review); err != nil {
		r.failf("%s asking for their own draft: %v", creator.role, err)
		return
	}
	after := time.Now()
	for _, p := range accepters {
		draft, ask := askRolesSeen(r, p, review.ID)
		if draft.Seq != review.Seq || draft.Round != review.Round {
			r.failf("%s: draft at seq %d round %d, want %d and %d", p.role, draft.Seq, draft.Round, review.Seq, review.Round)
		}
		if ask == nil {
			r.failf("%s may accept the draft but sees no request", p.role)
			continue
		}
		if ask.By != creator.actor || ask.Seq != review.Seq {
			r.failf("%s: request %+v, want seq %d by %+v", p.role, *ask, review.Seq, creator.actor)
		}
		if ask.Time.Before(before) || ask.Time.After(after) {
			r.failf("%s: request at %s, want between %s and %s", p.role, ask.Time, before, after)
		}
	}
}

func askRolesForbidden(r *rig, who string, p askRolesPerson, review api.DraftReview) {
	if err := askRolesAsk(r, p, review); api.CodeOf(err) != api.CodeForbidden {
		r.failf("%s asking: got %v, want forbidden", who, err)
	}
}

func TestAskRoles(t *testing.T) {
	attackServer(t, []serverCheck{
		{"OwnerAsks", func(r *rig) {
			owner, editor, viewer := askRolesTeam(r)
			review := askRolesDraft(r, owner)
			askRolesNobodySees(r, "before asking", review.ID, owner, editor, viewer)
			askRolesRequested(r, owner, review, owner, editor)
			askRolesNobodySees(r, "after asking", review.ID, viewer)
		}},
		{"EditorAsksInALaterRound", func(r *rig) {
			owner, editor, viewer := askRolesTeam(r)
			first := askRolesDraft(r, editor)
			drafts := askRolesDrafts(r, editor)
			r.must(drafts.DropDraft(r.ctx, first.ID))
			r.must(drafts.ReopenDraft(r.ctx, first.ID))
			review, err := drafts.ReviewDraft(r.ctx, first.ID)
			r.must(err)
			if review.Seq != first.Seq || review.Round <= first.Round {
				r.failf("reopened at seq %d round %d, want seq %d and a round after %d", review.Seq, review.Round, first.Seq, first.Round)
			}
			askRolesRequested(r, editor, review, owner, editor)
			askRolesNobodySees(r, "after asking", review.ID, viewer)
		}},
		{"OnlyTheCreatorAsks", func(r *rig) {
			owner, editor, viewer := askRolesTeam(r)
			token, id := r.person("Emil", api.Editor)
			other := askRolesPerson{api.Editor, token.Secret, api.Actor{User: id}}
			review := askRolesDraft(r, editor)
			askRolesForbidden(r, "the owner", owner, review)
			askRolesForbidden(r, "another editor", other, review)
			askRolesForbidden(r, "a viewer", viewer, review)
			askRolesNobodySees(r, "after refusals", review.ID, owner, editor, other, viewer)
		}},
		{"CreatorBecomesViewer", func(r *rig) {
			owner, editor, _ := askRolesTeam(r)
			review := askRolesDraft(r, editor)
			askRolesRequested(r, editor, review, owner)
			r.must(r.account(owner.secret).SetMember(r.ctx, r.drive, editor.actor.User, api.Viewer))
			askRolesForbidden(r, "a creator who is now a viewer", editor, review)
			askRolesNobodySees(r, "after the role change", review.ID, owner, editor)
		}},
	})
}
