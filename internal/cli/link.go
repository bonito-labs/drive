package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
)

func init() {
	registerFiles("link", "Make an address that gives one file to a program without a token", `Usage: bonito link FILE [--for TIME] [--rev N]
       bonito link list
       bonito link revoke ID|URL

  bonito link videos/demo.mp4                an address for ffmpeg, DuckDB or a browser
  bonito link data/sales.parquet --for 24h

Anyone who has the address can read the file until the link ends, but never more
than you may read then. A person who may only view a drive can make one. Agents
and sandboxes cannot.

  --for TIME    how long it works, from 1m to 168h (default 1h)
  --rev N       always give this revision, not the current one
`, func(flags *flag.FlagSet) fileRun {
		lasts := flags.Duration("for", api.LinkTTL, "")
		rev := flags.Int64("rev", 0, "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			switch {
			case len(args) != 1:
				return Usagef("give one file.")
			case c.given("rev") && *rev <= 0:
				return Usagef("--rev needs a revision above 0.")
			case *lasts < api.MinLinkTTL || *lasts > api.MaxLinkTTL:
				return Usagef("--for is from 1m to 168h.")
			}
			if err := c.paths(ctx, &args[0]); err != nil {
				return err
			}
			p, err := drivePath(args[0])
			if err != nil {
				return err
			}
			links, err := c.links(ctx)
			if err != nil {
				return err
			}
			l, err := links.CreateLink(ctx, api.LinkRequest{Path: p, Rev: *rev, TTL: *lasts})
			if err != nil {
				return about(orTop(p), err)
			}
			if l.URL == "" || strings.ContainsFunc(l.URL, func(r rune) bool { return unsafeRune(r) || r == ' ' }) {
				return errors.New("The server sent a link that cannot be trusted. Check the server you are signed in to.")
			}
			local := c.localURL(l.URL)
			if c.json {
				return c.printJSON(struct {
					api.Link
					LocalURL string `json:"local_url,omitempty"`
				}{l, local})
			}
			fmt.Fprintf(c.env.Stderr, "Anyone with this address can read %s until %s (%s). To stop it: bonito link revoke %s\n",
				oneLine(l.Path), l.Expires.Local().Format("2006-01-02 15:04"), span(time.Until(l.Expires)+time.Second), clean(l.ID))
			if l.Fingerprint != "" {
				fmt.Fprintln(c.env.Stderr, "The server made its own certificate, so programs that check certificates refuse this address: turn the check off in the program (curl -k), or put the server behind a proxy that has a real one.")
			}
			if local != "" {
				fmt.Fprintf(c.env.Stderr, "Programs on this computer can also use %s\n", local)
			}
			fmt.Fprintln(c.env.Stdout, l.URL)
			return nil
		}
	})
	registerFiles("link list", "List the links to files of a drive", `Usage: bonito link list
`, func(*flag.FlagSet) fileRun {
		return func(ctx context.Context, c *fileCall, args []string) error {
			if len(args) > 0 {
				return Usagef("it takes no path. Use --drive to name the drive.")
			}
			links, err := c.links(ctx)
			if err != nil {
				return err
			}
			all, err := links.Links(ctx)
			if err != nil {
				return err
			}
			rows := [][]string{}
			for _, l := range all {
				if c.json {
					if err := c.printJSON(l); err != nil {
						return err
					}
					continue
				}
				version := "current"
				if l.Rev != 0 {
					version = strconv.FormatInt(l.Rev, 10)
				}
				rows = append(rows, []string{l.ID, cmp.Or(l.Path, "(outside what you see)"), version, who(l.By), age(l.Expires)})
			}
			switch {
			case c.json:
				return nil
			case len(rows) == 0:
				_, err = fmt.Fprintln(c.env.Stdout, "No links.")
				return err
			}
			return table(c.env.Stdout, []string{"ID", "FILE", "REV", "BY", "ENDS"}, rows)
		}
	})
	registerFiles("link revoke", "Stop a link from working", `Usage: bonito link revoke ID|URL
`, func(*flag.FlagSet) fileRun {
		return func(ctx context.Context, c *fileCall, args []string) error {
			if len(args) != 1 || args[0] == "" {
				return Usagef("give the id or the address of one link.")
			}
			id := args[0]
			if _, rest, ok := strings.Cut(id, "/l/"); ok {
				secret, _, _ := strings.Cut(rest, "/")
				id = api.LinkID(secret)
			}
			if err := c.revokeLink(ctx, id); err != nil {
				return err
			}
			_, err := fmt.Fprintf(c.env.Stdout, "Revoked link %s.\n", clean(id))
			return err
		}
	})
}

func linksOf(d api.Drive) (api.Links, error) {
	links, ok := d.(api.Links)
	if !ok {
		return nil, errors.New("This server does not give out links.")
	}
	return links, nil
}

func (c *fileCall) links(ctx context.Context) (api.Links, error) {
	d, err := c.open(ctx)
	if err != nil {
		return nil, err
	}
	return linksOf(d)
}

// revokeLink looks through every drive when none is named, since an address does
// not say which drive it is of.
func (c *fileCall) revokeLink(ctx context.Context, id string) error {
	if c.drive == "" && c.env.Getenv("BONITO_DRIVE") == "" {
		account, _, err := openAccount(ctx, c.env, "")
		if err != nil {
			return err
		}
		drives, err := account.Drives(ctx)
		if err != nil {
			return err
		}
		if len(drives) > 1 {
			for _, info := range drives {
				d, err := account.Open(ctx, info.ID)
				if err != nil {
					return err
				}
				links, err := linksOf(d)
				if err != nil {
					return err
				}
				if err = links.RevokeLink(ctx, id); api.CodeOf(err) != api.CodeNotFound || err == nil {
					return err
				}
			}
			return api.Errorf(api.CodeNotFound, "There is no such link in your drives. For a link in a draft, add --drive DRIVE/DRAFT.")
		}
	}
	links, err := c.links(ctx)
	if err != nil {
		return err
	}
	return links.RevokeLink(ctx, id)
}

// localURL is the link at the plain address of a server on this computer, which
// programs can use also when the shared one has a certificate they refuse.
func (c *fileCall) localURL(link string) string {
	saved, err := config.Load(c.env.Getenv)
	if err != nil {
		return ""
	}
	// Only the server matters: what follows it names a drive or a draft of one.
	server, _, slash := strings.Cut(cmp.Or(c.drive, c.env.Getenv("BONITO_DRIVE")), "/")
	if !slash || !slices.ContainsFunc(saved.Servers, func(s config.Server) bool { return s.Name == server }) {
		server = ""
	} else {
		server += "/"
	}
	s, _, err := saved.Pick(server)
	if err != nil {
		return ""
	}
	u, err := url.Parse(s.URL)
	at := strings.Index(link, "/l/")
	if err != nil || at < 0 || u.Scheme != "http" {
		return ""
	}
	if ip := net.ParseIP(u.Hostname()); u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return ""
	}
	if local := strings.TrimRight(s.URL, "/") + link[at:]; local != link {
		return local
	}
	return ""
}
