package cli

import (
	"context"
	"flag"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func init() {
	register(Command{Name: "token", Summary: "List tokens", Hidden: true, Run: tokenList})
	register(Command{Name: "token list", Summary: "List tokens", Run: tokenList})
	register(Command{Name: "token create", Summary: "Make a token for an agent or a sandbox", Run: tokenCreate})
	register(Command{Name: "token extend", Summary: "Change when a token ends", Run: tokenExtend})
	register(Command{Name: "token revoke", Summary: "Stop a token from working", Run: tokenRevoke})
}

// sandboxTTL is how long a sandbox token lasts when --ttl is not given.
const sandboxTTL = time.Hour

func tokenList(ctx context.Context, env Env, args []string) error {
	fs := flags("token list")
	server := fs.String("server", "", "the saved `server` to ask")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, ok, err := parse(env, fs, args, "token list", 0); !ok {
		return err
	}
	account, _, err := openAccount(ctx, env, *server)
	if err != nil {
		return err
	}
	tokens, err := account.Tokens(ctx)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(env.Stdout, append([]api.TokenInfo{}, tokens...))
	}
	if len(tokens) == 0 {
		fmt.Fprintln(env.Stdout, "No tokens.")
		return nil
	}
	// Grants name drives by id. Without the list, the ids are shown.
	names := map[string]string{}
	if drives, err := account.Drives(ctx); err == nil {
		for _, d := range drives {
			names[d.ID] = d.Name
		}
	}
	rows := make([][]string, len(tokens))
	for i, t := range tokens {
		used, expires := "never", "never"
		if t.LastUsed != nil {
			used = age(*t.LastUsed)
		}
		if t.Expires != nil {
			expires = age(*t.Expires)
		}
		rows[i] = []string{t.ID, t.Label, string(t.Kind), access(t.Grants, names), age(t.Created), used, expires}
	}
	return table(env.Stdout, []string{"ID", "LABEL", "KIND", "ACCESS", "CREATED", "LAST USED", "EXPIRES"}, rows)
}

func access(grants []api.Grant, names map[string]string) string {
	if len(grants) == 0 {
		return "everything you can"
	}
	out := make([]string, len(grants))
	for i, g := range grants {
		out[i] = g.Drive
		if name, ok := names[g.Drive]; ok {
			out[i] = name
		}
		if g.Folder != "" {
			out[i] += "/" + g.Folder
		}
		if !g.Write {
			out[i] += " (read only)"
		}
	}
	return strings.Join(out, ", ")
}

func tokenCreate(ctx context.Context, env Env, args []string) error {
	fs := flags("token create")
	label := fs.String("label", "", "`name` shown beside every change made with it (required)")
	kind := fs.String("kind", string(api.AgentToken), "agent or sandbox")
	server := fs.String("server", "", "the saved `server` to ask")
	drive := fs.String("drive", "", "limit it to this `drive`")
	folder := fs.String("folder", "", "limit it to this `folder` of the drive")
	readOnly := fs.Bool("read-only", false, "let it read but not change files")
	var ttl lifetime
	fs.Var(&ttl, "ttl", "`time` until it stops working, such as 1h or 30d")
	asJSON := fs.Bool("json", false, "print JSON")
	usage := "token create --label NAME"
	if _, ok, err := parse(env, fs, args, usage, 0); !ok {
		return err
	}
	given := map[string]bool{}
	empty := ""
	fs.Visit(func(f *flag.Flag) {
		given[f.Name] = true
		if f.Value.String() == "" {
			empty = f.Name
		}
	})
	// An empty variable in a script must not widen what the token may do.
	switch {
	case empty != "":
		return Usagef("--%s is empty.", empty)
	case *label == "":
		return Usagef("type it as: bonito %s", usage)
	case *kind != string(api.AgentToken) && *kind != string(api.SandboxToken):
		return Usagef("--kind is agent or sandbox, not %q.", *kind)
	case given["ttl"] && ttl <= 0:
		return Usagef("--ttl must be more than zero, such as 1h.")
	}
	req := api.TokenRequest{Label: *label, Kind: api.TokenKind(*kind), TTL: time.Duration(ttl)}
	if req.Kind == api.SandboxToken && req.TTL == 0 {
		req.TTL = sandboxTTL
	}

	var account api.Account
	var scope string
	if given["drive"] || given["folder"] || *readOnly {
		if given["folder"] {
			p := &drivePicker{env: env, command: "token create", server: *server, drive: drive}
			if err := p.cut(ctx, folder); err != nil {
				return err
			}
		}
		name, err := onDrive(*server, *drive)
		if err != nil {
			return err
		}
		a, d, err := findDrive(ctx, env, name)
		if err != nil {
			return err
		}
		account = a
		req.Grants = []api.Grant{{Drive: d.ID, Folder: strings.Trim(*folder, "/"), Write: !*readOnly}}
		scope = access(req.Grants, map[string]string{d.ID: called(d)})
	} else {
		a, _, err := openAccount(ctx, env, *server)
		if err != nil {
			return err
		}
		account, scope = a, access(nil, nil)
	}

	token, err := account.CreateToken(ctx, req)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(env.Stdout, token)
	}
	lasts := "does not expire"
	if req.TTL > 0 {
		lasts = "expires in " + req.TTL.String()
	}
	fmt.Fprintf(env.Stderr, "Token %s (%s) can use %s and %s.\nThe secret is shown only this once. Keep it private.\n",
		clean(token.Info.ID), clean(*label), clean(scope), lasts)
	fmt.Fprintln(env.Stdout, clean(token.Secret))
	return nil
}

// lifetime is a --ttl: a duration that may also be given in days.
type lifetime time.Duration

func (l *lifetime) String() string { return time.Duration(*l).String() }

func (l *lifetime) Set(text string) error {
	const day = 24 * time.Hour
	if days, ok := strings.CutSuffix(text, "d"); ok {
		n, err := strconv.ParseUint(days, 10, 16)
		*l = lifetime(time.Duration(n) * day)
		return err
	}
	d, err := time.ParseDuration(text)
	*l = lifetime(d)
	return err
}

func tokenExtend(ctx context.Context, env Env, args []string) error {
	fs := flags("token extend")
	server := fs.String("server", "", "the saved `server` to ask")
	when := fs.String("ttl", "", "`time` from now until it stops working, such as 30d, or none")
	asJSON := fs.Bool("json", false, "print JSON")
	const usage = "token extend ID --ttl 30d"
	rest, ok, err := parse(env, fs, args, usage, 1)
	if !ok {
		return err
	}
	var ttl lifetime
	if *when != "none" {
		if ttl.Set(*when) != nil || ttl <= 0 {
			return Usagef("type it as: bonito %s (or --ttl none)", usage)
		}
	}
	account, _, err := openAccount(ctx, env, *server)
	if err != nil {
		return err
	}
	token, err := account.ExtendToken(ctx, rest[0], time.Duration(ttl))
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(env.Stdout, token)
	}
	ends := "does not expire"
	if token.Expires != nil {
		ends = "expires " + token.Expires.Local().Format("2 January 2006 at 15:04")
	}
	fmt.Fprintf(env.Stdout, "Token %s (%s) now %s.\n", clean(token.ID), clean(token.Label), ends)
	return nil
}

func tokenRevoke(ctx context.Context, env Env, args []string) error {
	fs := flags("token revoke")
	server := fs.String("server", "", "the saved `server` to ask")
	rest, ok, err := parse(env, fs, args, "token revoke ID", 1)
	if !ok {
		return err
	}
	account, _, err := openAccount(ctx, env, *server)
	if err != nil {
		return err
	}
	before, listErr := account.Tokens(ctx)
	me, _ := account.Me(ctx) // first, as it may be our own token
	ended, err := account.RevokeToken(ctx, rest[0])
	if err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "Revoked token %s.\n", clean(rest[0]))
	sayEnded(env, ended)
	sayLate(env, me.Server)
	if listErr != nil {
		return nil
	}
	after, err := account.Tokens(ctx)
	if err != nil {
		return nil // it may have been our own
	}
	left := map[string]bool{rest[0]: true}
	for _, t := range after {
		left[t.ID] = true
	}
	for _, t := range before {
		if !left[t.ID] {
			fmt.Fprintf(env.Stdout, "It had made %s (%s), which ended with it.\n", clean(t.ID), clean(t.Label))
		}
	}
	return nil
}

// sayEnded says what stopped working together with a token.
func sayEnded(env Env, e api.Ended) {
	var parts []string
	for _, one := range []struct {
		n         int
		one, many string
	}{
		{e.Invites, "1 invitation", "%d invitations"},
		{e.SignIns, "1 unfinished sign-in", "%d unfinished sign-ins"},
		{e.Links, "1 link to a file", "%d links to files"},
	} {
		if one.n == 1 {
			parts = append(parts, one.one)
		} else if one.n > 1 {
			parts = append(parts, fmt.Sprintf(one.many, one.n))
		}
	}
	if len(parts) > 0 {
		fmt.Fprintf(env.Stdout, "Also ended, as it had made them: %s.\n", strings.Join(parts, ", "))
	}
}
