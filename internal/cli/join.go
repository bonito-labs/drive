package cli

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os/user"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/config"
)

func init() {
	register(Command{Name: "join", Summary: "Join a drive with an invite link", Run: joinDrive})
}

type joinResult struct {
	Server   string `json:"server"`
	Drive    string `json:"drive,omitempty"`
	Folder   string `json:"folder,omitempty"`
	NoFolder string `json:"folder_problem,omitempty"`

	MountInstance string        `json:"mount_instance,omitempty"`
	Steering      *steeringNote `json:"steering,omitempty"`
}

func joinDrive(ctx context.Context, env Env, args []string) (err error) {
	fs := flags("join")
	name := fs.String("name", "", "your `NAME`, as others will see it")
	insecure := fs.Bool("insecure", false, "allow a link without encryption")
	asJSON := fs.Bool("json", false, "print JSON")
	rest, ok, err := parse(env, fs, args, "join LINK, or join - to read the link from the input", 1)
	if !ok {
		return err
	}
	if *asJSON {
		defer func() {
			if err != nil {
				_ = printJSON(env.Stdout, map[string]any{"error": map[string]string{"code": string(api.CodeOf(err)), "message": message(err)}})
			}
		}()
	}
	typed := rest[0]
	if typed == "-" {
		if typed, err = bufio.NewReader(io.LimitReader(env.Stdin, 4096)).ReadString('\n'); err != nil && err != io.EOF {
			return err
		}
	}
	// Windows cmd passes the quotes along.
	link, err := client.ParseLink(strings.Trim(strings.TrimSpace(typed), `'"`))
	if err != nil {
		return err
	}
	switch {
	case link.Kind == "device":
		return Usagef("this link approves a computer. Run bonito approve CODE on a computer that is signed in.")
	case !*insecure && unencrypted(link.URL):
		return errors.New("This link is not encrypted, so others on the network could read it and your files. Ask for another, or add --insecure.")
	}
	c, err := config.Load(env.Getenv)
	if err != nil {
		return err
	}
	cfg := client.Config{URL: link.URL, Fingerprint: link.Fingerprint}
	known, isKnown := knownServer(c, link.URL, link.Fingerprint)

	// A saved sign-in that has ended is replaced by the one made now.
	var me api.Me
	if isKnown {
		saved := cfg
		saved.Token = known.Token
		me, err = client.New(saved).Me(ctx)
		if err != nil && api.CodeOf(err) != api.CodeUnauthorized {
			return err
		}
		if err == nil && link.Kind == "join" {
			cfg.Token = known.Token
		}
	}
	entry := config.Server{Name: known.Name, URL: link.URL, Fingerprint: link.Fingerprint, Drive: known.Drive}
	var joined api.Joined

	if link.Kind == "signin" {
		token, err := client.Redeem(ctx, cfg, link.Code, hostName())
		if err != nil {
			return err
		}
		entry.Token = token.Secret
		// The sign-in this one replaces must not be left working.
		if me.Token.ID != "" {
			old := cfg
			old.Token = known.Token
			_, _ = client.New(old).RevokeToken(ctx, me.Token.ID)
		}
	} else {
		preview, err := client.PreviewInvite(ctx, cfg, link.Code)
		if err != nil {
			return err
		}
		fmt.Fprintf(env.Stderr, "%s invites you to %s as %s, on the server %s at %s.\n",
			clean(preview.By), clean(preview.Drive), clean(string(preview.Role)), clean(preview.Server), clean(link.URL))
		if cfg.Token != "" && *name != "" && *name != me.User.Name {
			fmt.Fprintf(env.Stderr, "This computer is signed in to that server as %s, so you join as %s and not as %s.\n", clean(me.User.Name), clean(me.User.Name), clean(*name))
		}
		// One pasted line is enough: nothing is asked, and a name that is taken
		// gets a number. A refused name does not spend the invite.
		own := cfg.Token == "" && *name == ""
		if own {
			*name = userName()
		}
		base := *name
		joined, err = client.Join(ctx, cfg, link.Code, *name, hostName())
		if own && api.CodeOf(err) == api.CodeInvalid {
			base = "Guest"
			*name = base
			joined, err = client.Join(ctx, cfg, link.Code, *name, hostName())
		}
		for n := 2; own && api.CodeOf(err) == api.CodeExists && n <= 9; n++ {
			*name = fmt.Sprintf("%s %d", base, n)
			joined, err = client.Join(ctx, cfg, link.Code, *name, hostName())
		}
		if cfg.Token == "" && !*asJSON && api.CodeOf(err) == api.CodeExists {
			return api.Errorf(api.CodeExists, "%s Add --name NAME to the same line.", message(err))
		}
		if err != nil {
			return err
		}
		if own {
			program := self(env)
			fmt.Fprintf(env.Stderr, "You join as %s, from the user name of this computer.\nFor another name, the server's owner runs bonito person remove %s and sends a new link; join it with %s join --name NAME.\n",
				clean(*name), quote(*name), program)
		}
		entry.Token = cfg.Token
		if joined.Token != nil {
			entry.Token = joined.Token.Secret
		}
	}

	// The invite is spent, so save the sign-in before asking for anything more.
	cfg.Token = entry.Token
	account := client.New(cfg)
	wanted, drive := entry.Name, joined.Drive.Name
	if wanted == "" {
		u, _ := url.Parse(link.URL)
		wanted = u.Hostname()
		if me, err := account.Me(ctx); err == nil {
			wanted = me.Server.Name
		}
	}
	mounted := joined.Drive.Name
	if drive != "" {
		if drives, err := account.Drives(ctx); err == nil {
			if drive = kept(drives, joined.Drive); drive == joined.Drive.ID {
				mounted = drive
			}
		}
	}
	if drive == "" && entry.Drive == "" {
		if drives, err := account.Drives(ctx); err == nil && len(drives) > 0 {
			drive = kept(drives, drives[0])
		}
	}
	if err := saveServer(env, &entry, wanted, drive); err != nil {
		return err
	}

	result := joinResult{Server: entry.Name, Drive: entry.Drive}
	if joined.Drive.Name != "" {
		result.Drive = mounted
	}
	if mountDrive != nil && result.Drive != "" {
		live, err := mountDrive(ctx, env, entry.Name+"/"+result.Drive)
		result.Folder, result.Steering, result.MountInstance = live.Folder, live.Steering, live.Instance
		if err != nil {
			if ctx.Err() != nil {
				return err
			}
			result.NoFolder = noFolder(env, err)
		}
	}
	if *asJSON {
		return printJSON(env.Stdout, result)
	}
	if link.Kind == "signin" {
		fmt.Fprintf(env.Stdout, "This computer is now signed in to %s.\n", clean(entry.Name))
	} else {
		fmt.Fprintf(env.Stdout, "You joined %s. It is saved as %s/%s.\n", clean(cmp.Or(joined.Drive.Name, result.Drive)), clean(entry.Name), clean(result.Drive))
	}
	if result.Folder != "" {
		fmt.Fprintf(env.Stdout, "Folder: %s\n", clean(result.Folder))
	}
	result.Steering.tell(env, entry.Name+"/"+result.Drive)
	if result.NoFolder != "" {
		fmt.Fprintf(env.Stdout, "No folder: %s\n", result.NoFolder)
	}
	printNext(env, result.Folder == "", [][2]string{
		{"ls", "list the files"},
		{"mount", "see them as a folder"},
		{"open", "see them in the browser"},
		{"connect", "connect an agent"},
	})
	if result.Folder != "" {
		return afterMount(ctx, env, unsetLoginFlags(), false)
	}
	return nil
}

// unencrypted reports plain HTTP to another computer.
func unencrypted(address string) bool {
	return strings.HasPrefix(strings.ToLower(address), "http://") && !onThisComputer(address)
}

// knownServer finds the saved server an address leads to. A server with its own
// certificate is known by that, wherever it is now: a token must not go to
// whatever else has taken its address.
func knownServer(c *config.Config, address, fingerprint string) (config.Server, bool) {
	i := slices.IndexFunc(c.Servers, func(s config.Server) bool {
		if fingerprint != "" || s.Fingerprint != "" {
			return strings.EqualFold(s.Fingerprint, fingerprint)
		}
		return strings.TrimRight(s.URL, "/") == strings.TrimRight(address, "/")
	})
	if i < 0 {
		return config.Server{}, false
	}
	return c.Servers[i], true
}

// saveServer keeps a sign-in under entry's name, or a free one made from wanted,
// and makes it the default when there is none. drive may be empty.
func saveServer(env Env, entry *config.Server, wanted, drive string) error {
	return config.Update(env.Getenv, func(c *config.Config) error {
		if entry.Name == "" {
			entry.Name = freeName(c, wanted)
		}
		entry.Drive = cmp.Or(entry.Drive, drive)
		c.Set(*entry)
		if c.Default == "" && entry.Drive != "" {
			c.Default = entry.Name + "/" + entry.Drive
		}
		return nil
	})
}

// userName is what a new person is called when no name is given.
func userName() string {
	u, err := user.Current()
	if err != nil {
		return "Guest"
	}
	return cmp.Or(strings.TrimSpace(u.Name), u.Username, "Guest")
}
