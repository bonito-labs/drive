package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
)

func init() {
	register(Command{Name: "logout", Summary: "Sign this computer out of a server", Run: logout})
}

const logoutWait = 5 * time.Second

func logout(ctx context.Context, env Env, args []string) error {
	fs := flags("logout")
	yes := fs.Bool("yes", false, "sign out even if nothing else could sign in again")
	rest, ok, err := parse(env, fs, args, "logout [SERVER]", -1)
	if !ok {
		return err
	}
	if len(rest) > 1 {
		return Usagef("type it as: bonito logout [SERVER]")
	}
	c, err := config.Load(env.Getenv)
	if err != nil {
		return err
	}
	name := ""
	if len(rest) == 1 {
		name = rest[0]
	} else {
		picked, _, err := c.Pick("")
		if err != nil {
			return err
		}
		name = picked.Name
	}
	i := slices.IndexFunc(c.Servers, func(s config.Server) bool { return s.Name == name })
	if i < 0 {
		return api.Errorf(api.CodeNotFound, "There is no saved server called %q. Run bonito status to see them.", clean(name))
	}
	saved := c.Servers[i]
	account := dial(saved, session(env))
	asking, cancel := context.WithTimeout(ctx, logoutWait)
	defer cancel()
	me, err := account.Me(asking)
	if err == nil && onThisComputer(saved.URL) && !*yes {
		tokens, err := account.Tokens(asking)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(tokens, func(t api.TokenInfo) bool { return t.Kind == api.DeviceToken && t.ID != me.Token.ID }) {
			return errors.New("This is the only computer signed in to the server here, so you could not get back in. Add another first with bonito invite --me, or add --yes.")
		}
	}
	if err := leaveServer(ctx, c.Dir(), saved.Name, *yes); err != nil {
		return err
	}
	var ended api.Ended
	var agents []string
	if err == nil {
		ctx, cancel := context.WithTimeout(ctx, logoutWait)
		defer cancel()
		ended, agents, err = signOut(ctx, account, me.Token.ID)
	}
	revoked := err == nil || api.CodeOf(err) == api.CodeUnauthorized
	if err := config.Update(env.Getenv, func(c *config.Config) error {
		c.Remove(saved.Name)
		return nil
	}); err != nil {
		return err
	}
	if revoked {
		fmt.Fprintf(env.Stdout, "Signed out of %s.\n", clean(saved.Name))
		if len(agents) > 0 {
			fmt.Fprintf(env.Stdout, "The access that this computer gave to agents ended too: %s.\n", strings.Join(agents, ", "))
		}
		sayEnded(env, ended)
		return nil
	}
	// A server of this computer that does not run was most likely stopped on purpose.
	if dir, derr := dataFolder(env, ""); derr == nil && onThisComputer(saved.URL) && !revoked {
		if _, kept := os.Stat(filepath.Join(dir, "bonito.db")); kept == nil {
			if _, on := running(ctx, dir); !on {
				program := self(env)
				fmt.Fprintf(env.Stdout, "Signed out of %s. Its server on this computer is stopped, so it still lists this sign-in; the key is deleted here.\nTo sign in again: %s up, then %s admin sign-in. %s token list then shows the old one, to revoke.\n",
					clean(saved.Name), program, program, program)
				return nil
			}
		}
	}
	fmt.Fprintf(env.Stdout, "Forgot %s, but could not reach it to end the access.\nOn a computer signed in there, run bonito token list, then bonito token revoke ID for this one.\n", clean(saved.Name))
	return nil
}

// signOut ends the access of this computer. The server lets agents outlive the
// computer that made them, since a new sign-in here replaces the old one.
func signOut(ctx context.Context, account api.Account, own string) (all api.Ended, agents []string, err error) {
	tokens, err := account.Tokens(ctx)
	if err != nil {
		return all, nil, err
	}
	for _, t := range tokens {
		if t.MadeBy != own || t.Kind == api.DeviceToken {
			continue
		}
		ended, err := account.RevokeToken(ctx, t.ID)
		if err != nil && api.CodeOf(err) != api.CodeNotFound {
			return all, agents, err
		}
		all.Add(ended)
		agents = append(agents, clean(t.Label))
	}
	ended, err := account.RevokeToken(ctx, own)
	all.Add(ended)
	return all, agents, err
}
