package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/config"
)

var dial = func(s config.Server, session string) api.Account {
	return client.New(client.Config{URL: s.URL, Token: s.Token, Session: session, Fingerprint: s.Fingerprint, Moved: savedMove(os.Getenv, s)})
}

// OpenDrive opens the drive a command means. name is "server/drive", a drive
// name or id, or empty for the default. With "/draft" after it, or by its id, it
// is a draft.
func OpenDrive(ctx context.Context, env Env, name string) (api.Drive, error) {
	account, info, err := findAsCaller(ctx, env, name)
	if err != nil {
		return nil, err
	}
	return account.Open(ctx, info.ID)
}

// openAccount connects to the named server, or to the default one.
func openAccount(_ context.Context, env Env, server string) (api.Account, config.Server, error) {
	name := ""
	if server != "" {
		name = server + "/"
	}
	c, err := config.Load(env.Getenv)
	if err != nil {
		return nil, config.Server{}, err
	}
	s, _, err := c.Pick(name)
	if err != nil {
		return nil, config.Server{}, err
	}
	return dial(s, session(env)), s, nil
}

// findDrive is openAccount for the commands that concern one drive.
func findDrive(ctx context.Context, env Env, name string) (api.Account, api.DriveInfo, error) {
	var none api.DriveInfo
	c, err := config.Load(env.Getenv)
	if err != nil {
		return nil, none, err
	}
	return chooseDrive(ctx, env, c, name)
}

func chooseDrive(ctx context.Context, env Env, c *config.Config, name string) (api.Account, api.DriveInfo, error) {
	var none api.DriveInfo
	s, want, err := c.Pick(name)
	if err != nil {
		return nil, none, err
	}
	account := dial(s, session(env))
	of, draft, isDraft := strings.Cut(want, "/")
	if isDraft {
		drives, err := account.Drives(ctx)
		if err != nil {
			return nil, none, err
		}
		if err := oneCalled(ctx, account, drives, of); err != nil {
			return nil, none, err
		}
	}
	if isDraft || strings.HasPrefix(want, "dft_") {
		d, err := account.Open(ctx, want)
		if api.CodeOf(err) == api.CodeNotFound && isDraft {
			return nil, none, api.Errorf(api.CodeNotFound, "There is no draft %s of a drive %s. If %s is a server, it is not one that you are signed in to.", draft, of, of)
		} else if err != nil {
			return nil, none, err
		}
		info, err := d.Info(ctx)
		return account, info, err
	}
	drives, err := account.Drives(ctx)
	if err != nil {
		return nil, none, err
	}
	names := make([]string, len(drives))
	for i, d := range drives {
		names[i] = clean(d.Name)
	}
	list := strings.Join(names, ", ")
	if want == "" {
		switch len(drives) {
		case 1:
			return account, drives[0], nil
		case 0:
			return nil, none, errors.New("There are no drives yet. Run bonito drive create NAME.")
		}
		return nil, none, fmt.Errorf("There are several drives: %s. Add --drive NAME.", list)
	}
	if err := oneCalled(ctx, account, drives, want); err != nil {
		return nil, none, err
	}
	i := slices.IndexFunc(drives, func(d api.DriveInfo) bool { return d.ID == want })
	if i < 0 {
		i = slices.IndexFunc(drives, func(d api.DriveInfo) bool { return d.Name == want })
	}
	if i < 0 {
		if len(drives) == 0 {
			list = "none yet"
		}
		return nil, none, api.Errorf(api.CodeNotFound, "There is no drive %q. You have: %s.", want, list)
	}
	return account, drives[i], nil
}

// severalDrives refuses a name that more than one drive has. It is not an
// api.Error, so that nothing takes it for a name of no drive.
type severalDrives string

func (e severalDrives) Error() string { return string(e) }

// oneCalled refuses name if it could mean more than one of drives.
func oneCalled(ctx context.Context, account api.Account, drives []api.DriveInfo, name string) error {
	var same []string
	for _, d := range drives {
		if d.ID == name {
			return nil
		}
		if d.Name == name {
			same = append(same, d.ID)
		}
	}
	if len(same) < 2 {
		return nil
	}
	slices.Sort(same)
	for i, id := range same {
		// An access that may not list members still gets the ids.
		members, _ := account.Members(ctx, id)
		for _, m := range members {
			if m.Role == api.Owner {
				same[i] = id + " (owner " + clean(m.User.Name) + ")"
				break
			}
		}
	}
	return severalDrives(fmt.Sprintf("%d drives are called %s: %s. Use the id in place of the name.", len(same), clean(name), strings.Join(same, ", ")))
}

// kept is how a drive is saved: by name, or by id when others have the name.
func kept(drives []api.DriveInfo, d api.DriveInfo) string {
	if slices.ContainsFunc(drives, func(o api.DriveInfo) bool { return o.ID != d.ID && o.Name == d.Name }) {
		return d.ID
	}
	return d.Name
}

// called is how messages name a drive.
func called(d api.DriveInfo) string {
	if d.Draft != "" {
		return "the draft " + d.Name
	}
	return d.Name
}

func session(env Env) string {
	return cmp.Or(env.Getenv("BONITO_SESSION"), env.Getenv("CLAUDE_CODE_SESSION_ID"),
		env.Getenv("CODEX_SESSION_ID"), env.Getenv("CODEX_THREAD_ID"))
}

// onDrive puts --server in front of a drive name.
func onDrive(server, drive string) (string, error) {
	if server == "" {
		return drive, nil
	}
	if strings.Contains(server, "/") {
		return "", fmt.Errorf("--server takes the name of a server, and %s has a slash.", clean(server))
	}
	named, _, ok := strings.Cut(drive, "/")
	if !ok {
		return server + "/" + drive, nil
	}
	if named != server {
		return "", Usagef("--server %s and %s name different servers. Use one of them.", clean(server), clean(drive))
	}
	return drive, nil
}

// register adds a command whose errors are safe to print.
func register(c Command) {
	run := c.Run
	c.Run = func(ctx context.Context, env Env, args []string) error {
		if forPeople(c.Name, args) {
			if err := noAgent(env); err != nil {
				return err
			}
		}
		err := run(ctx, env, args)
		if err == nil || clean(err.Error()) == err.Error() {
			return err
		}
		// A bare refusal stays one, so that it still prints without its code.
		if refusal, ok := err.(*api.Error); ok {
			safe := *refusal
			safe.Message = clean(safe.Message)
			return &safe
		}
		return cleanError{err}
	}
	Register(c)
}

type cleanError struct{ err error }

func (e cleanError) Error() string { return clean(e.err.Error()) }
func (e cleanError) Unwrap() error { return e.err }

func flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// parse reads flags before, between and after the other arguments, of which
// there must be want, or any number if want is negative. usage is what follows
// "bonito " in the help. When ok is false the command returns err, which is nil
// after --help.
func parse(env Env, fs *flag.FlagSet, args []string, usage string, want int) (rest []string, ok bool, err error) {
	for len(args) > 0 {
		if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
			printUsage(env.Stdout, fs, usage)
			return nil, false, nil
		} else if err != nil {
			return nil, false, Usagef("%s. Run bonito %s --help.", clean(err.Error()), fs.Name())
		}
		left := fs.Args()
		if used := len(args) - len(left); used > 0 && args[used-1] == "--" {
			rest = append(rest, left...)
			break
		}
		if len(left) == 0 {
			break
		}
		rest, args = append(rest, left[0]), left[1:]
	}
	if want >= 0 && (len(rest) != want || slices.Contains(rest, "")) {
		return nil, false, Usagef("type it as: bonito %s", usage)
	}
	return rest, true, nil
}

func printUsage(w io.Writer, fs *flag.FlagSet, usage string) {
	fmt.Fprintf(w, "usage: bonito %s\n", usage)
	fs.VisitAll(func(f *flag.Flag) {
		value, text := flag.UnquoteUsage(f)
		fmt.Fprintf(w, "  %-18s %s\n", strings.TrimSpace("--"+f.Name+" "+value), text)
	})
}

// printJSON writes v. Names are untrusted, and encoding/json leaves some
// characters a terminal acts on as they are, so those are escaped here.
func printJSON(w io.Writer, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	out := make([]byte, 0, len(data)+1)
	for len(data) > 0 {
		r, size := utf8.DecodeRune(data)
		if r != '\n' && unsafeRune(r) {
			out = fmt.Appendf(out, `\u%04x`, r)
		} else {
			out = append(out, data[:size]...)
		}
		data = data[size:]
	}
	_, err = w.Write(append(out, '\n'))
	return err
}

// unsafeRune reports control characters and those that reorder text.
func unsafeRune(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == ' ' || r == ' '
}

// clean makes untrusted text safe to show on one line of a terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unsafeRune(r) {
			return -1
		}
		return r
	}, s)
}

// table writes rows in columns under header, cleaning every cell.
func table(w io.Writer, header []string, rows [][]string) error {
	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, row := range append([][]string{header}, rows...) {
		cells := make([]string, len(row))
		for i, cell := range row {
			cells[i] = clean(cell)
		}
		fmt.Fprintln(t, strings.Join(cells, "\t"))
	}
	return t.Flush()
}

// age says when t was, or how soon it will be.
func age(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < 0:
		return "in " + span(-d+time.Second)
	case d < time.Minute:
		return "just now"
	}
	return span(d) + " ago"
}

func span(d time.Duration) string {
	const day = 24 * time.Hour
	switch {
	case d < time.Minute:
		return "under 1m"
	case d < time.Hour:
		return fmt.Sprintf("%dm", d/time.Minute)
	case d < 2*day:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d < 60*day:
		return fmt.Sprintf("%dd", d/day)
	case d < 730*day:
		return fmt.Sprintf("%dmo", d/(30*day))
	}
	return fmt.Sprintf("%dy", d/(365*day))
}
