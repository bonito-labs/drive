package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
)

func init() {
	register(Command{Name: "member", Summary: "List who is in a drive", Hidden: true, Run: memberList})
	register(Command{Name: "member list", Summary: "List who is in a drive", Run: memberList})
	register(Command{Name: "member set", Summary: "Add someone to a drive or change their role", Run: memberSet})
	register(Command{Name: "member remove", Summary: "Remove someone from a drive", Run: memberRemove})
	register(Command{Name: "invite list", Summary: "List invites that can still be used", Run: inviteList})
	register(Command{Name: "invite revoke", Summary: "Cancel an invite", Run: inviteRevoke})
}

// onOneDrive parses a command about one drive and finds that drive. When ok is
// false the command returns err.
func onOneDrive(ctx context.Context, env Env, name, usage string, args []string, want int, asJSON *bool) (account api.Account, d api.DriveInfo, rest []string, ok bool, err error) {
	fs := flags(name)
	drive := fs.String("drive", "", "the `drive`, or server/drive")
	server := fs.String("server", "", "the saved `server` it is on")
	if asJSON != nil {
		fs.BoolVar(asJSON, "json", false, "print JSON")
	}
	rest, ok, err = parse(env, fs, args, usage, want)
	if !ok {
		return
	}
	full, err := onDrive(*server, *drive)
	if err == nil {
		account, d, err = findDrive(ctx, env, full)
	}
	return account, d, rest, err == nil, err
}

func memberList(ctx context.Context, env Env, args []string) error {
	var asJSON bool
	account, d, _, ok, err := onOneDrive(ctx, env, "member list", "member list", args, 0, &asJSON)
	if !ok {
		return err
	}
	members, err := account.Members(ctx, d.ID)
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(env.Stdout, append([]api.Membership{}, members...))
	}
	rows := make([][]string, len(members))
	for i, m := range members {
		rows[i] = []string{m.User.Name, string(m.Role), m.User.ID}
	}
	return table(env.Stdout, []string{"NAME", "ROLE", "ID"}, rows)
}

// findMember looks for a user, given by id or name, among the members. found is
// false when nobody matches.
func findMember(members []api.Membership, who string) (user api.User, found bool, err error) {
	if i := slices.IndexFunc(members, func(m api.Membership) bool { return m.User.ID == who }); i >= 0 {
		return members[i].User, true, nil
	}
	var ids []string
	for _, m := range members {
		if m.User.Name == who {
			user, ids = m.User, append(ids, clean(m.User.ID))
		}
	}
	if len(ids) > 1 {
		return api.User{}, false, fmt.Errorf("Several people are called %q. Use an id instead: %s.", who, strings.Join(ids, ", "))
	}
	return user, len(ids) == 1, nil
}

func findPerson(users []api.User, who string) (user api.User, found bool, err error) {
	all := make([]api.Membership, len(users))
	for i, u := range users {
		all[i].User = u
	}
	return findMember(all, who)
}

func memberSet(ctx context.Context, env Env, args []string) error {
	account, d, rest, ok, err := onOneDrive(ctx, env, "member set", "member set USER owner|editor|viewer", args, 2, nil)
	if !ok {
		return err
	}
	who, role := rest[0], api.Role(rest[1])
	if role != api.Owner && role != api.Editor && role != api.Viewer {
		return Usagef("the role is owner, editor or viewer, not %q.", rest[1])
	}
	members, err := account.Members(ctx, d.ID)
	if err != nil {
		return err
	}
	user, found, err := findMember(members, who)
	if err != nil {
		return err
	}
	if !found {
		// The admin knows everyone. For others the server says what to do.
		if users, err := account.Users(ctx); err == nil {
			if user, found, err = findPerson(users, who); err != nil {
				return err
			}
		}
	}
	if !found {
		user = api.User{ID: who, Name: who}
	}
	if err := account.SetMember(ctx, d.ID, user.ID, role); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "%s is now %s of %s.\n", clean(user.Name), role, clean(d.Name))
	return nil
}

func memberRemove(ctx context.Context, env Env, args []string) error {
	account, d, rest, ok, err := onOneDrive(ctx, env, "member remove", "member remove USER", args, 1, nil)
	if !ok {
		return err
	}
	members, err := account.Members(ctx, d.ID)
	if err != nil {
		return err
	}
	user, found, err := findMember(members, rest[0])
	if err != nil {
		return err
	}
	if !found {
		return api.Errorf(api.CodeNotFound, "Nobody called %q is in %s. Run bonito member list.", rest[0], clean(d.Name))
	}
	me, _ := account.Me(ctx) // first, as it may be ourselves
	if err := account.RemoveMember(ctx, d.ID, user.ID); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "Removed %s from %s.\n", clean(user.Name), clean(d.Name))
	sayLate(env, me.Server)
	return nil
}

func inviteList(ctx context.Context, env Env, args []string) error {
	var asJSON bool
	account, d, _, ok, err := onOneDrive(ctx, env, "invite list", "invite list", args, 0, &asJSON)
	if !ok {
		return err
	}
	invites, err := account.Invites(ctx, d.ID)
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(env.Stdout, append([]api.Invite{}, invites...))
	}
	if len(invites) == 0 {
		fmt.Fprintln(env.Stdout, "No invites are waiting.")
		return nil
	}
	rows := make([][]string, len(invites))
	for i, v := range invites {
		rows[i] = []string{v.ID, string(v.Role), age(v.Expires)}
	}
	return table(env.Stdout, []string{"ID", "ROLE", "EXPIRES"}, rows)
}

func inviteRevoke(ctx context.Context, env Env, args []string) error {
	account, d, rest, ok, err := onOneDrive(ctx, env, "invite revoke", "invite revoke ID", args, 1, nil)
	if !ok {
		return err
	}
	if err := account.RevokeInvite(ctx, d.ID, rest[0]); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "Revoked invite %s.\n", clean(rest[0]))
	return nil
}
