package cli

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/history"
)

func init() {
	registerFiles("undo", "Take back what someone or some agent did", `Usage: bonito undo COMMIT...
       bonito undo --session ID
       bonito undo --by WHO --since WHEN
       bonito undo --apply-review FILE

  bonito undo 152
  bonito undo --by codex --since 2h

Undo keeps later edits by others and lists what it cannot safely take back.
It asks first. Your answer covers only the commits in that preview. If the
plan changes, review it again. An undo is a commit too, so it can be undone.

A successful --dry-run exits 0 even when nothing can change.
With --dry-run --json, "done" lists planned changes and "left" lists what
would stay. An empty "done" means no changes are planned. A file can appear
in both lists. A separate --yes makes a fresh plan.
Applying a plan with anything left exits 4, even if some changes were made.
Check "commits" for what was saved.

To apply only a plan you reviewed, save the JSON and read it first.
Check "shared_create" for files another save also requested before
confirming their deletion in a terminal or with --apply-review.

  bonito undo --by codex --since 2h --dry-run --json > undo.json
  cat undo.json
  bonito undo --apply-review undo.json --json

Use your own unchanged preview. It selects the original drive, folder and
commits, even if the default changes or the same writer saves again.
If the plan changes, preview the original selection again. For previews
over 64 MiB, select fewer commits at a time.

A large undo can take several commits. Each run selects the commits once.
If it stops partway through, --json sets "incomplete" to true. Use --dry-run
to check what remains, even if "left" is empty. If someone reversed an undo
that this would repeat, --yes stops. Run the original command without --yes
in a terminal and review the whole selection before confirming. Undoing the
commit that brought files back affects only that commit.

  --session ID  everything this agent session did
  --by WHO      everything by this person or token, with --since
  --since WHEN  only after this, such as 30m, 2h, 3d or "2026-12-24 15:04"
  --in FOLDER   only in this folder
  --apply-review FILE  apply a saved JSON preview without asking (- for stdin)
  -m MESSAGE    say why
`+planUsage, func(flags *flag.FlagSet) fileRun {
		sessionID := flags.String("session", "", "")
		by := flags.String("by", "", "")
		sinceText := flags.String("since", "", "")
		in := flags.String("in", "", "")
		var apply string
		flags.Func("apply-review", "", func(file string) error {
			if file == "" || apply != "" {
				return errors.New("give --apply-review one preview file or - for stdin")
			}
			apply = file
			return nil
		})
		plan := planFlags(flags)
		return func(ctx context.Context, c *fileCall, args []string) error {
			if apply != "" {
				if len(args) != 0 || c.given("drive") || c.given("in") || c.given("session") ||
					c.given("by") || c.given("since") || c.given("yes") || c.given("dry-run") {
					return Usagef("use --apply-review FILE by itself. Only --json and -m can go with it.")
				}
				return plan.applyUndoReview(ctx, c, apply)
			}
			s := history.Selection{Session: *sessionID}
			for _, arg := range args {
				seq, err := strconv.ParseInt(arg, 10, 64)
				if err != nil || seq < 1 {
					return Usagef("%q is not a commit number. bonito history shows them.", oneLine(arg))
				}
				if !slices.Contains(s.Seqs, seq) {
					s.Seqs = append(s.Seqs, seq)
				}
			}
			switch {
			case len(args) > 0 && (*sessionID != "" || *by != "" || *sinceText != ""):
				return Usagef("give commit numbers, or --session or --by.")
			case len(args) == 0 && *sessionID == "" && *by == "":
				return Usagef("say what to undo. bonito history shows recent commits.")
			case *by != "" && *sinceText == "" && *sessionID == "":
				return Usagef("--by needs --since, such as --since 2h.")
			}
			var err error
			if s.Since, err = parseSince(*sinceText); err != nil {
				return err
			}
			if err := c.paths(ctx, in); err != nil {
				return err
			}
			if s.Folder, err = drivePath(*in); err != nil {
				return err
			}
			d, err := plan.open(ctx, c)
			if err != nil {
				return err
			}
			if *by != "" {
				if s.User, s.Label, err = history.Person(ctx, d, *by, s.Since); err != nil {
					return err
				}
			}
			if *plan.dryRun && c.json {
				return c.printUndoReview(ctx, d, s)
			}
			var review string
			return plan.run(ctx, c, true, func(o history.Options) (history.Result, error) {
				o.Once = *plan.yes
				if !*plan.dryRun && !*plan.yes {
					o.Review = &review
				}
				out := c.env.Stderr
				if *plan.dryRun {
					out = c.env.Stdout
				}
				if o.DryRun && !c.json && isOutTerminal(out) {
					o.Preview = &history.UndoPreview{}
				}
				result, err := history.Undo(ctx, d, s, o)
				if err == nil && o.Preview != nil {
					c.showUndoPreview(ctx, out, d, s, result, o.Preview)
				}
				if o.DryRun && o.Review != nil {
					// Pin both the commits and the files they would change while we ask.
					s.Seqs, review = result.Seqs, result.Review
				}
				return result, err
			})
		}
	})
}

// Keep the original result at the top level. Its seqs are the only commit
// numbers we replay, including for a session or a relative time window.
type undoReview struct {
	history.Result
	Drive     string            `json:"drive"`
	Prefix    string            `json:"prefix,omitempty"`
	Selection history.Selection `json:"selection"`
	Checksum  string            `json:"checksum,omitempty"`
}

func (c *fileCall) printUndoReview(ctx context.Context, d api.Drive, s history.Selection) error {
	info, err := d.Info(ctx)
	if err != nil {
		return err
	}
	result, err := history.Undo(ctx, d, s, history.Options{DryRun: true, Review: new(string)})
	if err != nil {
		return err
	}
	s.Seqs = nil
	r := undoReview{Result: result, Drive: cmp.Or(c.driveRef(info.ID), info.ID), Prefix: info.Prefix, Selection: s}
	return r.write(c.env.Stdout)
}

// The checksum catches edits to the displayed steps or selection. Only
// history.Undo can check the review against the drive and its revisions.
func (r undoReview) write(w io.Writer) error {
	r.Checksum = ""
	sum := sha256.New()
	if err := json.NewEncoder(sum).Encode(r); err != nil {
		return err
	}
	r.Checksum = fmt.Sprintf("%x", sum.Sum(nil))
	return jsonLines(w).Encode(r)
}

func (p planned) applyUndoReview(ctx context.Context, c *fileCall, file string) error {
	data, err := readReview(file, c.env.Stdin)
	if err != nil {
		return err
	}
	// Require the single object we printed, including its warnings. Duplicate
	// fields can make a JSON reader show a different plan from the one we read.
	var r undoReview
	var want bytes.Buffer
	if json.Unmarshal(data, &r) != nil || r.Drive == "" || r.Review == "" ||
		len(r.Seqs) == 0 || r.Selection.Seqs != nil || len(r.Commits) != 0 ||
		r.write(&want) != nil || !bytes.Equal(bytes.TrimSpace(data), bytes.TrimSpace(want.Bytes())) {
		return Usagef("--apply-review needs one unchanged preview from bonito undo --dry-run --json.")
	}
	c.drive = r.Drive
	d, err := p.open(ctx, c)
	if err != nil {
		return err
	}
	r.Selection.Seqs = r.Seqs
	return p.run(ctx, c, false, func(o history.Options) (history.Result, error) {
		o.Review = &r.Review
		return history.Undo(ctx, d, r.Selection, o)
	})
}

const planUsage = `  --dry-run     only show what would happen
  --yes         do not ask
`

type planned struct {
	dryRun, yes *bool
	message     *string
}

func planFlags(flags *flag.FlagSet) planned {
	return planned{flags.Bool("dry-run", false, ""), flags.Bool("yes", false, ""), flags.String("m", "", "")}
}

// open remembers the drive before applying the plan. A later undo of
// these commits must still refer to this drive if its name changes.
func (p planned) open(ctx context.Context, c *fileCall) (api.Drive, error) {
	d, err := c.open(ctx)
	if err != nil || *p.dryRun {
		return d, err
	}
	info, err := d.Info(ctx)
	if err != nil {
		return nil, err
	}
	c.name, c.again = c.drive, quote(c.drive)
	if arg := c.takeBackDrive(info.ID); arg != "" {
		c.name, c.again = cmp.Or(c.drive, info.Name), arg
	}
	return d, nil
}

func (c *fileCall) takeBackDrive(id string) string {
	ref := c.driveRef(id)
	if arg := recoveryArg(ref); arg != "" || ref == "" {
		return arg
	}
	// Show where the alias goes instead of silently choosing a default server.
	if recoveryArg(id) == "" {
		return `"<server/drive ID>"`
	}
	return `"<saved server name>/` + id + `"`
}

// recoveryArg quotes one argument for a printed command. An empty result
// for a nonempty value means the caller must show a placeholder instead.
func recoveryArg(ref string) string {
	if runtime.GOOS != "windows" {
		return quote(ref)
	}
	// Keep simple names bare. cmd treats single quotes literally, while
	// PowerShell treats even curly apostrophes as quotes.
	if strings.IndexFunc(ref, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("-_./", r)
	}) < 0 {
		return ref
	}
	// Reject values that either shell could expand or unquote.
	const special = "\"$`%!\u201c\u201d\u201e\u201f"
	if strings.ContainsAny(ref, special) || clean(ref) != ref {
		return ""
	}
	return `"` + ref + `"`
}

// Keep even the only saved server in the reference. A different one may be
// the default by the time someone takes the change back.
// Without a sign-in there is no saved drive to select.
func (c *fileCall) driveRef(id string) string {
	if id == "" {
		return ""
	}
	agent, a, cfg, err := connectedAgent(c.env)
	if err != nil {
		return ""
	}
	if agent == "" {
		cfg, err = config.Load(c.env.Getenv)
		if err != nil {
			return ""
		}
	} else {
		cfg.Use(a.current(cfg))
	}
	server, _, err := cfg.Pick(c.drive)
	if err != nil {
		return ""
	}
	if server.Name != "" {
		id = server.Name + "/" + id
	}
	return id
}

// hintDrive gives history and dry runs the same --drive as a completed undo.
// An interactive undo already saved it before asking for confirmation.
func (c *fileCall) hintDrive(ctx context.Context, d api.Drive) string {
	drive := c.again
	if drive == "" {
		if info, err := d.Info(ctx); err == nil {
			drive = c.takeBackDrive(info.ID)
		}
	}
	if drive == "" {
		return ""
	}
	return " --drive " + drive
}

// run shows what will happen, asks if it has to, and does it.
func (p planned) run(ctx context.Context, c *fileCall, ask bool, do func(history.Options) (history.Result, error)) error {
	o := history.Options{Message: *p.message, Session: session(c.env), DryRun: true}
	person := isTerminal(c.env.Stdin)
	if *p.dryRun || ask && !*p.yes {
		plan, err := do(o)
		if err != nil {
			return err
		}
		if *p.dryRun && c.json {
			return c.printJSON(plan)
		}
		to, most := c.env.Stderr, 20
		if *p.dryRun {
			to, most = c.env.Stdout, len(plan.Done)+len(plan.Left)
		}
		if plan.Scope != "" {
			fmt.Fprintln(to, oneLine(plan.Scope))
		}
		if len(plan.Done) > most && slices.ContainsFunc(plan.Done[most:], func(s history.Step) bool { return s.SharedCreate }) {
			fmt.Fprintln(to, "Another save also requested at least one file omitted below. Use --dry-run to see which files will go to the trash.")
		}
		showSteps(to, plan, most)
		undoWithConflicts := len(plan.Seqs) > 0 && len(plan.Left) > 0
		switch {
		case undoWithConflicts && len(plan.Done) > 0:
			fmt.Fprintf(to, "Applying this plan would undo only part of the selection and exit %d.\n", ExitConflict)
		case undoWithConflicts && *p.dryRun:
			fmt.Fprintf(to, "There is nothing to change. Applying this plan would exit %d.\n", ExitConflict)
		case len(plan.Done) == 0:
			fmt.Fprintln(c.env.Stderr, "There is nothing to change.")
		}
		if *p.dryRun || len(plan.Done) == 0 {
			if !*p.dryRun && c.json {
				if err := c.printJSON(plan); err != nil {
					return err
				}
			}
			return leftOver(plan, *p.dryRun)
		}
		if !person {
			if slices.ContainsFunc(plan.Done, func(s history.Step) bool { return s.SharedCreate }) {
				return errors.New("Nothing was changed. Run undo in a terminal to review and confirm these files.")
			}
			return errors.New("Nothing was changed. There is nobody to ask, so add --yes.")
		}
		if ok, err := confirm(c.env, "Do this?"); err != nil || !ok {
			fmt.Fprintln(c.env.Stderr, "Nothing was changed.")
			return err
		}
	}
	o.DryRun = false
	if person {
		o.Deletes = api.GuardMeant
	}
	result, err := do(o)
	incomplete := err != nil && len(result.Commits) > 0 && len(result.Seqs) > 0
	if c.json && (err == nil || len(result.Commits) > 0) {
		if writeErr := c.printJSON(struct {
			history.Result
			Incomplete bool `json:"incomplete,omitempty"`
		}{result, incomplete}); writeErr != nil {
			err = errors.Join(err, writeErr)
		}
	}
	on, again := "", ""
	if c.name != "" {
		on, again = " on the drive "+clean(c.name), " --drive "+c.again
	}
	if err != nil {
		if len(result.Commits) > 0 {
			if len(result.Seqs) > 0 {
				status := exitStatus(err)
				if incomplete && status == ExitFailed {
					status = ExitConflict
				}
				return Exit(status, fmt.Errorf("Undo confirmed %s in %s%s. To take that back: bonito undo%s%s. To preview what remains, run the original selection with --dry-run. %w",
					counted(len(result.Done), "change"), commitList(result.Commits), on, numbers(result.Commits), again, err))
			}
			return fmt.Errorf("Only a part was done, in %s. Run it again to go on. %w", commitList(result.Commits), err)
		}
		return err
	}
	if !c.json {
		showSteps(c.env.Stdout, result, 20)
		if len(result.Commits) == 0 {
			fmt.Fprintln(c.env.Stderr, "There is nothing to change.")
		} else {
			fmt.Fprintf(c.env.Stdout, "Done in %s%s. To take that back: bonito undo%s%s\n", commitList(result.Commits), on, again, numbers(result.Commits))
		}
	}
	return leftOver(result, false)
}

func leftOver(r history.Result, dryRun bool) error {
	if len(r.Left) > 0 && !dryRun {
		return Exit(ExitConflict, nil)
	}
	return nil
}

// showSteps lists what changes and what stays, up to most of each.
func showSteps(w io.Writer, r history.Result, most int) {
	list := func(steps []history.Step, action func(history.Step) string) {
		for i, s := range steps {
			if i == most {
				fmt.Fprintf(w, "and %d more. Use --dry-run to see all.\n", len(steps)-most)
				break
			}
			fmt.Fprintf(w, "%-9s %s  %s\n", action(s), oneLine(s.Path), oneLine(s.Text))
		}
	}
	list(r.Done, func(s history.Step) string { return string(s.Action) })
	if len(r.Left) > 0 {
		fmt.Fprintln(w, "These stay as they are:")
		list(r.Left, func(history.Step) string { return "" })
	}
}

func commitList(seqs []int64) string {
	if len(seqs) == 1 {
		return fmt.Sprintf("commit %d", seqs[0])
	}
	return fmt.Sprintf("commits%s", numbers(seqs))
}

func numbers(seqs []int64) string {
	var text strings.Builder
	for _, seq := range seqs {
		fmt.Fprintf(&text, " %d", seq)
	}
	return text.String()
}
