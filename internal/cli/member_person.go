package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/bonito-labs/drive/internal/api"
)

func init() {
	register(Command{Name: "person", Summary: "List who can use the server", Hidden: true, Run: personList})
	register(Command{Name: "person list", Summary: "List who can use the server", Run: personList})
	register(Command{Name: "person remove", Summary: "End all access of a person", Run: personRemove})
}

func personList(ctx context.Context, env Env, args []string) error {
	fs := flags("person list")
	server := fs.String("server", "", "the saved `server` to ask")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, ok, err := parse(env, fs, args, "person list", 0); !ok {
		return err
	}
	account, _, err := openAccount(ctx, env, *server)
	if err != nil {
		return err
	}
	users, err := account.Users(ctx)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(env.Stdout, append([]api.User{}, users...))
	}
	rows := make([][]string, len(users))
	for i, u := range users {
		role := ""
		if u.Admin {
			role = "admin"
		}
		rows[i] = []string{u.Name, u.ID, role}
	}
	return table(env.Stdout, []string{"NAME", "ID", "ROLE"}, rows)
}

func personRemove(ctx context.Context, env Env, args []string) error {
	fs := flags("person remove")
	server := fs.String("server", "", "the saved `server` to ask")
	yes := fs.Bool("yes", false, "remove without asking")
	rest, ok, err := parse(env, fs, args, "person remove PERSON", 1)
	if !ok {
		return err
	}
	account, _, err := openAccount(ctx, env, *server)
	if err != nil {
		return err
	}
	users, err := account.Users(ctx)
	if err != nil {
		return err
	}
	user, found, err := findPerson(users, rest[0])
	if err != nil {
		return err
	}
	if !found {
		return api.Errorf(api.CodeNotFound, "Nobody called %q is on this server. Run bonito person list.", rest[0])
	}
	if !*yes {
		if !isTerminal(env.Stdin) {
			return errors.New("Nobody was removed. There is nobody to ask, so add --yes.")
		}
		if ok, err := ask(ctx, env, fmt.Sprintf("Remove %s from every drive and sign out their computers and agents?", clean(user.Name))); err != nil {
			return err
		} else if !ok {
			fmt.Fprintln(env.Stdout, "Nobody was removed.")
			return nil
		}
	}
	if err := account.RemoveUser(ctx, user.ID); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "Removed %s. Their files and history stay.\n", clean(user.Name))
	return nil
}
