package cli

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/config"
)

func init() {
	register(Command{Name: "invite", Summary: "Invite a person, or add your other computer", Run: invite})
	register(Command{Name: "share", Summary: "Turn local network or configured relay sharing on or off", Run: share})
}

const (
	inviteTTL = 168 * time.Hour
	myTTL     = time.Hour
	myMaxTTL  = 24 * time.Hour
)

func invite(ctx context.Context, env Env, args []string) error {
	fs := flags("invite")
	role := fs.String("role", string(api.Editor), "editor, viewer or owner")
	ttl := fs.Duration("ttl", 0, "`time` the link works, such as 24h (default: 168h, with --me 1h)")
	drive := fs.String("drive", "", "the `drive`, or server/drive")
	server := fs.String("server", "", "the saved `server` it is on")
	me := fs.Bool("me", false, "add a computer of your own, signed in as you")
	yes := fs.Bool("yes", false, "let the local network reach this server without asking, if it cannot yet")
	at := fs.String("at", "", "put this `ADDRESS` of this server in the link, such as its private network address")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, ok, err := parse(env, fs, args, "invite [options]", 0); !ok {
		return err
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if _, err := netip.ParseAddr(*at); *at != "" && err != nil && !localName.MatchString(*at) {
		return Usagef("--at takes an IP address or a .local name of the server, not %q.", *at)
	}
	switch r := api.Role(*role); {
	case r != api.Owner && r != api.Editor && r != api.Viewer:
		return Usagef("--role is editor, viewer or owner, not %q.", *role)
	case *me && given["role"]:
		return Usagef("--me signs the other computer in as you, so it takes no --role.")
	case given["ttl"] && *ttl <= 0:
		return Usagef("--ttl must be more than zero, such as 24h.")
	case *me && *ttl > myMaxTTL:
		return Usagef("--me links last at most 24h.")
	}
	name, err := onDrive(*server, *drive)
	if err != nil {
		return err
	}
	c, err := config.Load(env.Getenv)
	if err != nil {
		return err
	}
	saved, _, err := c.Pick(name)
	if err != nil {
		return err
	}

	var account api.Account
	var info api.DriveInfo
	if !*me {
		if account, info, err = findDrive(ctx, env, name); err != nil {
			return err
		}
	}
	if err := shareForLinks(ctx, env, saved, *yes); err != nil {
		return err
	}
	var link, kind string
	var expires time.Time
	if *me {
		made, err := client.SignInLink(ctx, clientConfig(saved), cmp.Or(*ttl, myTTL))
		if err != nil {
			return err
		}
		link, expires, kind = made.URL, made.Expires, "signin"
	} else {
		made, err := account.CreateInvite(ctx, info.ID, api.Role(*role), cmp.Or(*ttl, inviteTTL))
		if err != nil {
			return err
		}
		link, expires, kind = made.URL, made.Expires, "join"
	}
	// A registration can drop after the preflight, and non-admins cannot
	// perform that check. Never hand someone a local-only sign-in link.
	if strings.HasPrefix(link, "http://") && onThisComputer(link) {
		return errors.New("This server is reachable only on its own computer. Run bonito reach there before inviting another computer.")
	}
	if *at != "" {
		if link, err = linkAt(link, *at); err != nil {
			return err
		}
	}
	command, err := joinCommand(link, kind)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(env.Stdout, struct {
			Command string    `json:"command"`
			Link    string    `json:"link"`
			Expires time.Time `json:"expires"`
		}{command, link, expires})
	}
	lasts := span(time.Until(expires) + time.Minute)
	if *me {
		fmt.Fprintf(env.Stderr, "Run this on your other computer. It will be signed in as you. It works once, for %s.\n", lasts)
	} else {
		fmt.Fprintf(env.Stderr, "Send this to the person you invite to %s as %s. It works once, for %s.\n", clean(info.Name), clean(*role), lasts)
	}
	if onThisComputer(link) {
		fmt.Fprintln(env.Stderr, "This link only works on this computer, as it has no network address. bonito reach says how others can get here.")
	}
	fmt.Fprintln(env.Stdout, command)
	return nil
}

var localName = regexp.MustCompile(`(?i)^[a-z0-9-]+(\.[a-z0-9-]+)*\.local$`)

// joinCommand is the line that redeems a link. It is pasted into a shell, and the
// link comes from the server.
func joinCommand(link, kind string) (string, error) {
	if l, err := client.ParseLink(link); err != nil || l.Kind != kind || strings.ContainsFunc(link, func(r rune) bool {
		return unsafeRune(r) || unicode.IsSpace(r) || strings.ContainsRune("'\"`\\$", r)
	}) {
		return "", errors.New("The server sent a link that cannot be trusted. Check the server you are signed in to.")
	}
	return "bonito join '" + link + "'", nil
}

// linkAt leads a link to another address of the same server. Only a link that
// pins the server's certificate can: the certificate is what says it is the same.
func linkAt(link, address string) (string, error) {
	l, err := client.ParseLink(link)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(link)
	if err != nil {
		return "", err
	}
	if l.Fingerprint == "" {
		return "", fmt.Errorf("Links of this server already lead to %s. Leave --at out.", clean(l.URL))
	}
	u.Host = net.JoinHostPort(address, u.Port())
	return u.String(), nil
}

// shareForLinks offers to turn sharing on when the server's links would lead
// nowhere from another computer.
func shareForLinks(ctx context.Context, env Env, s config.Server, yes bool) error {
	state, err := serverShare(ctx, s, nil)
	// Only the server's admin may ask. Others get the links the server has.
	if api.CodeOf(err) == api.CodeForbidden || api.CodeOf(err) == api.CodeNotFound {
		return nil
	}
	if state.relayPending() {
		return errors.New("The relay is disconnected. Bonito is retrying. Run bonito reach before inviting another computer.")
	}
	if err != nil || state.Share || !onThisComputer(state.URL) {
		return err
	}
	if state.Relay {
		return errors.New("Relay sharing is off. Run bonito share on before inviting another computer.")
	}
	if !yes {
		if !isTerminal(env.Stdin) {
			return errors.New("Only this computer can reach this server, so a link would lead nowhere. Add --yes to let other computers on this network reach it, or run bonito share on first.")
		}
		fmt.Fprintln(env.Stderr, "Only this computer can reach this server now. For a link to work, other computers on this network have to reach it.\nThey still need the link or a sign-in to see anything, and the connection is encrypted.")
		if ok, err := ask(ctx, env, "Let them reach it?"); err != nil {
			return err
		} else if !ok {
			return errors.New("No link was made.")
		}
	}
	on := true
	if state, err = serverShare(ctx, s, &on); err != nil {
		return err
	}
	said := "Other computers on this network can now reach this server"
	if u, err := url.Parse(state.URL); err == nil && u.Port() != "" {
		said += " on port " + clean(u.Port())
	}
	fmt.Fprintln(env.Stderr, said+". Undo with bonito share off.")
	return nil
}

func share(ctx context.Context, env Env, args []string) error {
	fs := flags("share")
	server := fs.String("server", "", "the saved `server` to change")
	asJSON := fs.Bool("json", false, "print JSON")
	rest, ok, err := parse(env, fs, args, "share on|off", 1)
	if !ok {
		return err
	}
	if rest[0] != "on" && rest[0] != "off" {
		return Usagef("type it as: bonito share on|off")
	}
	_, saved, err := openAccount(ctx, env, *server)
	if err != nil {
		return err
	}
	on := rest[0] == "on"
	state, err := serverShare(ctx, saved, &on)
	if err != nil {
		return err
	}
	switch {
	case *asJSON:
		return printJSON(env.Stdout, state)
	case state.relayPending():
		fmt.Fprintln(env.Stdout, pendingRelay)
	case state.Relay && state.Share:
		fmt.Fprintf(env.Stdout, "Shared through Bonito relay at %s\n", clean(state.URL))
	case state.Share:
		fmt.Fprintf(env.Stdout, "Shared with the local network at %s\n", clean(state.URL))
		if state.Fingerprint != "" {
			fmt.Fprintf(env.Stdout, "Certificate: %s\n", clean(state.Fingerprint))
		}
	default:
		fmt.Fprintln(env.Stdout, "Sharing is off. Other computers on the network cannot reach this server.")
	}
	return nil
}

type shareState struct {
	Relay           bool   `json:"relay,omitempty"`
	RelayConnected  bool   `json:"relay_connected"`
	RelayRemembered bool   `json:"relay_remembered,omitempty"`
	Share           bool   `json:"share"`
	URL             string `json:"url"`
	Fingerprint     string `json:"fingerprint,omitempty"`
}

const pendingRelay = "Bonito relay: disconnected. Retrying automatically. Your drive is available on this computer."

func (s shareState) relayPending() bool {
	return s.Relay && s.Share && !s.RelayConnected
}

func clientConfig(s config.Server) client.Config {
	return client.Config{URL: s.URL, Token: s.Token, Fingerprint: s.Fingerprint, Moved: savedMove(os.Getenv, s)}
}

// serverShare asks a server who can reach it, after changing that if set says so.
func serverShare(ctx context.Context, s config.Server, set *bool) (shareState, error) {
	var state shareState
	method, body := http.MethodGet, []byte(nil)
	if set != nil {
		method, body = http.MethodPost, fmt.Appendf(nil, `{"share":%t}`, *set)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(s.URL, "/")+"/v1/server", bytes.NewReader(body))
	if err != nil {
		return state, err
	}
	req.Header.Set("Authorization", "Bearer "+s.Token)
	req.Header.Set("Content-Type", "application/json")
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	defer t.CloseIdleConnections()
	if s.Fingerprint != "" {
		// The pinned certificate takes the place of an authority's word.
		t.TLSClientConfig = &tls.Config{InsecureSkipVerify: true, VerifyConnection: func(c tls.ConnectionState) error {
			if !strings.EqualFold(client.Fingerprint(c.PeerCertificates[0]), s.Fingerprint) {
				return errors.New("its certificate is not the one saved here")
			}
			return nil
		}}
	}
	h := http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := h.Do(req)
	if err != nil {
		return state, api.Errorf(api.CodeUnavailable, "Cannot reach the server at %s: %v", s.URL, errors.Unwrap(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var refusal struct {
			Error *api.Error `json:"error"`
		}
		if json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<16)).Decode(&refusal) != nil || refusal.Error == nil {
			return state, fmt.Errorf("%s answered %d, and not as a Bonito server.", s.URL, resp.StatusCode)
		}
		return state, refusal.Error
	}
	// Earlier servers reported a pinned address for connected relays but
	// omitted relay_connected. An explicit false always takes precedence.
	var answer struct {
		shareState
		Connected *bool `json:"relay_connected"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<16)).Decode(&answer); err != nil {
		return state, err
	}
	state = answer.shareState
	if answer.Connected != nil {
		state.RelayConnected = *answer.Connected
	} else {
		state.RelayConnected = state.Relay && state.Share && state.Fingerprint != ""
	}
	return state, nil
}
