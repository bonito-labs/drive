package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/config"
)

func init() {
	register(Command{Name: "login", Summary: "Sign this computer in to a server", Run: login})
}

func login(ctx context.Context, env Env, args []string) error {
	fs := flags("login")
	trust := fs.String("trust", "", "`FINGERPRINT` of the server's own certificate")
	insecure := fs.Bool("insecure", false, "allow http:// to another computer")
	rest, ok, err := parse(env, fs, args, "login URL", 1)
	if !ok {
		return err
	}
	address := rest[0]
	if !strings.Contains(address, "://") {
		address = "https://" + address
	}
	u, err := url.Parse(strings.TrimRight(address, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Usagef("the address looks like https://host:port.")
	}
	u.User, u.RawQuery, u.Fragment = nil, "", ""
	address = u.String()
	if !*insecure && unencrypted(address) {
		return errors.New("http:// is not encrypted, so others on the network could read your files. Use https://, or add --insecure.")
	}
	cfg := client.Config{URL: address}
	if u.Scheme == "https" {
		if cfg.Fingerprint, err = pin(ctx, env, address, strings.TrimSpace(*trust)); err != nil {
			return err
		}
	} else if *trust != "" {
		return Usagef("--trust is for https:// addresses.")
	}
	start, err := client.StartDevice(ctx, cfg, hostName())
	if err != nil {
		return err
	}
	fmt.Fprintf(env.Stderr, "Code: %s\nOn a computer that is signed in, run: bonito approve %s\nOr open %s\nWaiting...\n",
		clean(start.UserCode), clean(start.UserCode), clean(start.URL))
	token, err := client.FinishDevice(ctx, cfg, start)
	if err != nil {
		return err
	}
	cfg.Token = token.Secret

	c, err := config.Load(env.Getenv)
	if err != nil {
		return err
	}
	known, replaces := knownServer(c, address, cfg.Fingerprint)
	entry := config.Server{Name: known.Name, URL: address, Token: token.Secret, Fingerprint: cfg.Fingerprint, Drive: known.Drive}
	account := client.New(cfg)
	wanted, drive := u.Hostname(), ""
	if me, err := account.Me(ctx); err == nil {
		wanted = me.Server.Name
	}
	if drives, err := account.Drives(ctx); err == nil && len(drives) > 0 {
		drive = kept(drives, drives[0])
	}
	if err := saveServer(env, &entry, wanted, drive); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "Signed in. The server is saved as %s.\n", clean(entry.Name))
	if replaces && known.Token != "" && known.Token != entry.Token {
		old := cfg
		old.Token = known.Token
		if err := endReplaced(ctx, client.New(old), account); err != nil {
			fmt.Fprintf(env.Stderr, "The earlier sign-in of this computer may still work, as it could not be ended: %s bonito token list shows it, and bonito token revoke ID ends it.\n", clean(message(err)))
		}
	}
	return nil
}

// endReplaced ends the sign-in that a new one replaced, once the new one works.
// The agents that it let in stay, as with bonito join.
func endReplaced(ctx context.Context, old, now api.Account) error {
	ctx, cancel := context.WithTimeout(ctx, logoutWait)
	defer cancel()
	if _, err := now.Me(ctx); err != nil {
		return err
	}
	me, err := old.Me(ctx)
	if err == nil {
		_, err = old.RevokeToken(ctx, me.Token.ID)
	}
	if api.CodeOf(err) == api.CodeUnauthorized { // it had ended already
		return nil
	}
	return err
}

// pin decides which certificate to hold an https server to: none when an
// authority vouches for it, otherwise one a person has agreed to.
func pin(ctx context.Context, env Env, address, trust string) (string, error) {
	fingerprint, trusted, err := client.Certificate(ctx, address)
	if err != nil {
		return "", err
	}
	switch {
	case trust != "":
		if !strings.EqualFold(trust, fingerprint) {
			return "", fmt.Errorf("The certificate there is %s, not the one you gave. Someone may be in between. Nothing was sent.", fingerprint)
		}
	case trusted:
		return "", nil
	case !isTerminal(env.Stdin):
		return "", fmt.Errorf("The server has its own certificate: %s. Compare it with bonito status there, then add --trust %s.", fingerprint, fingerprint)
	default:
		yes, err := ask(ctx, env, "The server has its own certificate:\n  "+clean(fingerprint)+"\nCompare it with bonito status there. Trust it?")
		if err != nil {
			return "", err
		}
		if !yes {
			return "", errors.New("Nothing was saved.")
		}
	}
	return fingerprint, nil
}
