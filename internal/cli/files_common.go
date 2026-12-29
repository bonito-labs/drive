package cli

import (
	"bufio"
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
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// fileCall is one run of a command that works on files.
type fileCall struct {
	env   Env
	flags *flag.FlagSet
	drive string
	json  bool
	typed []string // paths as typed
	reads *readLog

	trashed *string // the path that can mean something deleted
	name    string  // the drive to name with what was done
	again   string  // what --drive says to take it back
}

type fileRun func(ctx context.Context, c *fileCall, args []string) error

const sharedUsage = `  --drive NAME  the drive to use; a path can name it too, as NAME:PATH
  --json        print JSON, one object per line
  --help        show this help
`

// registerFiles adds a command. setup declares its flags and returns what runs it.
func registerFiles(name, summary, usage string, setup func(*flag.FlagSet) fileRun) {
	register(Command{Name: name, Summary: summary, Run: func(ctx context.Context, env Env, args []string) error {
		c := &fileCall{env: env, flags: flag.NewFlagSet(name, flag.ContinueOnError)}
		c.flags.SetOutput(io.Discard)
		c.flags.StringVar(&c.drive, "drive", "", "")
		c.flags.BoolVar(&c.json, "json", false, "")
		run := setup(c.flags)
		rest, help, err := parseMixed(c.flags, args)
		if err != nil {
			return err
		}
		if help {
			fmt.Fprint(env.Stdout, usage+sharedUsage)
			return nil
		}
		err = run(ctx, c, rest)
		if api.CodeOf(err) == api.CodeNotFound {
			err = c.didYouMean(ctx, err)
		}
		return err
	}})
}

// parseMixed reads flags wherever they stand among the other arguments, up to "--".
func parseMixed(flags *flag.FlagSet, args []string) (rest []string, help bool, err error) {
	var options []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			rest = append(rest, args[i+1:]...)
			break
		}
		if len(arg) < 2 || arg[0] != '-' {
			rest = append(rest, arg)
			continue
		}
		name, _, joined := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if name == "help" || name == "h" {
			return nil, true, nil
		}
		f := flags.Lookup(name)
		if f == nil {
			return nil, false, Usagef("there is no %q option. Run bonito %s --help.", arg, flags.Name())
		}
		options = append(options, arg)
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); joined || ok && b.IsBoolFlag() {
			continue
		}
		if i++; i == len(args) {
			return nil, false, Usagef("%s needs a value.", arg)
		}
		options = append(options, args[i])
	}
	if err := flags.Parse(options); err != nil {
		// An option value may itself contain ": parse error".
		if detail, ok := strings.CutSuffix(err.Error(), ": parse error"); ok {
			if strings.HasPrefix(detail, "invalid boolean value ") {
				return nil, false, Usagef("%s. Use true or false.", detail)
			}
			return nil, false, Usagef("%s, which needs a number.", detail)
		}
		return nil, false, Usagef("%s", err.Error())
	}
	return rest, false, nil
}

func (c *fileCall) given(name string) bool {
	found := false
	c.flags.Visit(func(f *flag.Flag) { found = found || f.Name == name })
	return found
}

func (c *fileCall) open(ctx context.Context) (api.Drive, error) {
	return openDrive(ctx, c.env, c.drive)
}

func (c *fileCall) commit(ctx context.Context, d api.Drive, message string, ops []api.Op) (api.CommitResult, error) {
	req := api.CommitRequest{Key: api.NewKey(), Session: session(c.env), Message: message, Ops: ops}
	if slices.ContainsFunc(ops, func(op api.Op) bool { return op.Kind == api.OpPut }) {
		req.Reads = c.sources(ctx, d)
	}
	return d.Commit(ctx, req)
}

func (c *fileCall) printJSON(v any) error { return jsonLines(c.env.Stdout).Encode(v) }

// jsonLines writes one value per line. encoding/json leaves some characters a
// terminal acts on as they are, so those are escaped on the way out.
func jsonLines(w io.Writer) *json.Encoder { return json.NewEncoder(escaped{w}) }

type escaped struct{ w io.Writer }

func (e escaped) Write(p []byte) (int, error) {
	out := make([]byte, 0, len(p))
	for data := p; len(data) > 0; {
		r, size := utf8.DecodeRune(data)
		if r != '\n' && unsafeRune(r) {
			out = fmt.Appendf(out, `\u%04x`, r)
		} else {
			out = append(out, data[:size]...)
		}
		data = data[size:]
	}
	if _, err := e.w.Write(out); err != nil {
		return 0, err
	}
	return len(p), nil
}

// report prints how one op ended.
func (c *fileCall) report(r api.OpResult) error {
	if c.json {
		return c.printJSON(r)
	}
	note := ""
	switch {
	case r.Outcome == api.Merged:
		note = " merged"
	case r.Outcome == api.Copied && r.Copy != nil:
		why := cmp.Or(r.Reason, "The file on the drive had changed, so both are kept.")
		note = " kept as " + oneLine(r.Copy.Path) + ". " + oneLine(why)
	}
	_, err := fmt.Fprintf(c.env.Stdout, "%s rev %d%s\n", oneLine(r.Entry.Path), r.Entry.Rev, note)
	return err
}

func (c *fileCall) buffered() *bufio.Writer { return bufio.NewWriter(c.env.Stdout) }

// drivePath turns what was typed into a drive path. The top of the drive is "".
func drivePath(arg string) (string, error) {
	p := arg
	for {
		trimmed := strings.TrimPrefix(strings.TrimPrefix(p, "./"), "/")
		if trimmed == p {
			break
		}
		p = trimmed
	}
	p = strings.TrimRight(p, "/")
	if p == "" || p == "." {
		return "", nil
	}
	return names.Clean(p)
}

func drivePaths(args []string) ([]string, error) {
	paths := make([]string, len(args))
	for i, arg := range args {
		var err error
		if paths[i], err = drivePath(arg); err != nil {
			return nil, err
		}
	}
	return paths, nil
}

// about puts the path in front of a refusal that may not name it.
func about(p string, err error) error {
	var refusal *api.Error
	if !errors.As(err, &refusal) {
		return err
	}
	named := *refusal
	named.Message = p + ": " + named.Message
	return &named
}

// misspelt says so when nothing is at p but something is under another case. It
// lists one folder for each part of p that is there, and no more.
func misspelt(ctx context.Context, d api.Drive, p string, err error) error {
	if api.CodeOf(err) != api.CodeNotFound || p == "" {
		return err
	}
	at := ""
	for part := range strings.SplitSeq(p, "/") {
		next := join(at, part)
		if _, serr := d.Stat(ctx, next); serr == nil {
			at = next
			continue
		}
		fold, other := names.Fold(part), ""
		for opt := (api.ListOptions{Folder: at}); ; {
			page, lerr := d.List(ctx, opt)
			if lerr != nil {
				return err
			}
			for _, e := range page.Entries {
				if e.Name != part && names.Fold(e.Name) == fold {
					other = e.Name
				}
			}
			if opt.Cursor = page.Cursor; opt.Cursor == "" || other != "" {
				break
			}
		}
		if other == "" {
			return err
		}
		return api.Errorf(api.CodeNotFound, "There is no %s. There is %s.", oneLine(next), oneLine(join(at, other)))
	}
	return err
}

// lookup finds the entry at a clean path, the top of the drive included.
func lookup(ctx context.Context, d api.Drive, p string) (api.Entry, error) {
	if p == "" {
		return api.Entry{ID: api.RootID, Kind: api.Folder}, nil
	}
	e, err := d.Stat(ctx, p)
	if err != nil {
		if hint := misspelt(ctx, d, p, err); hint != err {
			return e, hint
		}
		return e, about(p, err)
	}
	return e, nil
}

func lookupFile(ctx context.Context, d api.Drive, p string) (api.Entry, error) {
	e, err := lookup(ctx, d, p)
	if err == nil && e.Kind != api.File {
		err = fmt.Errorf("%s is a folder. Use bonito ls to see what is in it.", orTop(p))
	}
	return e, err
}

func orTop(p string) string {
	if p == "" {
		return "/"
	}
	return p
}

// eachEntry follows the cursors of a listing and calls page once for each page.
func eachEntry(ctx context.Context, d api.Drive, opt api.ListOptions, page func([]api.Entry) error) error {
	var previous *api.Snapshot
	for {
		got, err := d.List(ctx, opt)
		if err != nil {
			if hint := misspelt(ctx, d, opt.Folder, err); hint != err {
				return hint
			}
			return about(orTop(opt.Folder), err)
		}
		// Moving a name across the cursor can hide one entry and show another
		// twice. Continue at the first page's effective revision, even when
		// that page was empty. Older servers may omit the snapshot.
		if previous != nil && (got.Snapshot == nil || got.Snapshot.Epoch != previous.Epoch || got.Snapshot.Seq < previous.Seq) {
			return api.Errorf(api.CodeStale, "The drive changed during the listing. List it again.")
		}
		if opt.Cursor == "" && got.Snapshot != nil && (opt.AsOf == 0 || opt.AsOf > got.Snapshot.Seq) {
			opt.AsOf = got.Snapshot.Seq
		}
		previous = got.Snapshot
		if err := page(got.Entries); err != nil {
			return err
		}
		if opt.Cursor = got.Cursor; opt.Cursor == "" {
			return nil
		}
	}
}

// screenText keeps the text of a file from driving a terminal.
func screenText(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\t' && r != '\n' && unsafeRune(r) {
			return unicode.ReplacementChar
		}
		return r
	}, s)
}

// Show the local minute, including the offset when the clock repeats it.
func stamp(t time.Time) string { return historyMoment(t) }

// oneLine keeps text from other people from forging lines or driving a terminal.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unsafeRune(r) {
			return unicode.ReplacementChar
		}
		return r
	}, s)
}

func who(a api.Actor) string {
	if a.Label != "" {
		return oneLine(a.Name + " (" + a.Label + ")")
	}
	return oneLine(a.Name)
}

// isOutTerminal is replaced in tests.
var isOutTerminal = func(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
