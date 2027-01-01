package cli

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

// staleLooked is the most writes one run looks at.
const staleLooked = 50000

func init() {
	registerFiles("stale", "List work whose sources changed", `Usage: bonito stale [--all] [--text | --report] [FOLDER]
       bonito stale [--all] [--report] FILE
       bonito stale --check [--report] FILE

Lists files with changes to recorded inputs, newest first. A session can
read files it never uses. A commit can also leave out earlier reads.
With more than 20 inputs, the default list only shows changes to inputs
the output names. An empty list does not establish that a file is current.

Use a fresh session ID for each task. Keep it for the reads and writes
that belong together. Without a session ID, separate CLI commands do
not share reads. This example uses a Unix shell.

  BONITO_SESSION=q3-42 bonito cat data/sales.csv
  BONITO_SESSION=q3-42 bonito put q3.md reports/q3.md
  bonito history --inputs reports/q3.md

  bonito stale reports
  bonito stale reports/q3.md    text to paste into the agent that wrote it

  bonito stale --report reports/q3.md
  bonito stale --report --all reports

  bonito stale --check reports/q3.md && bonito cat reports/q3.md

For one file, --check includes all recorded input changes, even edits
from the same session. It exits 0 only when the check is complete, at
least one recorded input was checked and none changed. It cannot detect
unrecorded reads or tell whether the file is correct.

Changed inputs, no recorded inputs or an incomplete check give exit 1.
Other errors keep their usual exit codes. Success is silent. Add --report
or --json for the full JSON report.

--report prints one JSON object with any warnings inside. Without --check,
exit 0 means the report ran. Check status before using the result.
The first matching status wins.

  stale              at least one output has changed inputs
  ambiguous_restore  a restored file has unknown inputs
  partial            a scan or read limit, or missing server information
  hidden_only        all changes were filtered out (try --all)
  no_sources         no recorded inputs were available to compare
  clean              at least one input was checked and none changed

The complete field is false if more, at_limit or missing_hints is true
or unresolved has entries. A complete scan can still have hidden changes
or no sources. A clean folder can include files without recorded inputs.
Check each required file by name. Use --all to include same-session edits.
With --json alone, each changed output gets its own line instead.

  --text    print that text for every file listed
  --all     show all changes found in the recorded inputs
  --report  print one JSON object with status, coverage and changed outputs
  --check   exit 1 for changed, missing or uncertain inputs to one file
`, func(flags *flag.FlagSet) fileRun {
		keepAll := flags.Bool("all", false, "")
		text := flags.Bool("text", false, "")
		report := flags.Bool("report", false, "")
		check := flags.Bool("check", false, "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			if len(args) > 1 {
				return Usagef("give one path.")
			}
			if *report && *text {
				return Usagef("use --report or --text, not both.")
			}
			if *check && *text {
				return Usagef("use --check or --text, not both.")
			}
			if *check && len(args) == 0 {
				return Usagef("--check needs one file.")
			}
			p := ""
			if len(args) == 1 {
				if err := c.paths(ctx, &args[0]); err != nil {
					return err
				}
				var err error
				if p, err = drivePath(args[0]); err != nil {
					return err
				}
			}
			d, err := c.open(ctx)
			if err != nil {
				return err
			}
			e, err := lookup(ctx, d, p)
			if err != nil {
				return err
			}
			if e.Kind != api.File {
				if *check {
					return Usagef("%s is a folder. Give --check one file.", oneLine(orTop(p)))
				}
				return c.listStale(ctx, d, p, staleView{all: *keepAll, text: *text, report: *report, writer: true})
			}
			all := *keepAll || *check
			o, hidden, err := history.StaleFile(ctx, d, e, all)
			if err != nil {
				return about(p, err)
			}
			r := newStaleReport(orTop(p), api.File, all, fileStaleReport(o, hidden))
			if *check {
				return c.checkStale(r, *report || c.json)
			}
			if *report {
				return c.printJSON(r)
			}
			for _, w := range r.Warnings {
				fmt.Fprintln(c.env.Stderr, w)
			}
			switch {
			case o.Changed && c.json:
				return c.printJSON(o)
			case o.Changed:
				return c.handoff(ctx, d, o)
			case hidden == 0 && r.Checked && !c.json:
				fmt.Fprintf(c.env.Stderr, "No changes found in the recorded inputs checked for %s.\n", oneLine(p))
			}
			return nil
		}
	})
}

func (c *fileCall) checkStale(r staleReport, asJSON bool) error {
	if asJSON {
		if err := c.printJSON(r); err != nil {
			return err
		}
	} else {
		for _, w := range r.Warnings {
			fmt.Fprintln(c.env.Stderr, w)
		}
		if r.Stale {
			fmt.Fprintf(c.env.Stderr, "Recorded inputs changed for %s. Run bonito stale --all on this file for details.\n", oneLine(r.Target))
		}
	}
	if r.Status != staleStatusClean {
		return Exit(ExitFailed, nil)
	}
	return nil
}

type staleView struct {
	all, text, report, writer bool
}

type staleStatus string

const (
	staleStatusStale            staleStatus = "stale"
	staleStatusClean            staleStatus = "clean"
	staleStatusNoSources        staleStatus = "no_sources"
	staleStatusHiddenOnly       staleStatus = "hidden_only"
	staleStatusPartial          staleStatus = "partial"
	staleStatusAmbiguousRestore staleStatus = "ambiguous_restore"
)

type staleReport struct {
	Target       string           `json:"target"`
	Kind         api.Kind         `json:"kind"`
	Status       staleStatus      `json:"status"`
	Stale        bool             `json:"stale"`
	Complete     bool             `json:"complete"`
	Checked      bool             `json:"checked"`
	All          bool             `json:"all"`
	Hidden       int              `json:"hidden"`
	More         bool             `json:"more"`
	AtLimit      bool             `json:"at_limit"`
	MissingHints bool             `json:"missing_hints"`
	Outputs      []history.Origin `json:"outputs"`
	Unresolved   []api.Entry      `json:"unresolved"`
	Warnings     []string         `json:"warnings,omitempty"`
}

func fileStaleReport(o history.Origin, hidden int) history.StaleReport {
	if o.Incomplete {
		return history.StaleReport{Unresolved: []api.Entry{o.Entry}}
	}
	r := history.StaleReport{
		Hidden:  hidden,
		Checked: len(o.Inputs) > 0 || hidden > 0,
		AtLimit: len(o.Commit.Reads) == api.MaxReads,
	}
	if o.Changed {
		r.Outputs = []history.Origin{o}
	}
	return r
}

func newStaleReport(target string, kind api.Kind, all bool, r history.StaleReport) staleReport {
	if r.Outputs == nil {
		r.Outputs = []history.Origin{}
	}
	if r.Unresolved == nil {
		r.Unresolved = []api.Entry{}
	}
	stale := len(r.Outputs) > 0
	complete := !r.More && !r.AtLimit && !r.MissingHints && len(r.Unresolved) == 0
	var status staleStatus
	switch {
	case stale:
		status = staleStatusStale
	case len(r.Unresolved) > 0:
		status = staleStatusAmbiguousRestore
	case !complete:
		status = staleStatusPartial
	case r.Hidden > 0:
		status = staleStatusHiddenOnly
	case !r.Checked:
		status = staleStatusNoSources
	default:
		status = staleStatusClean
	}
	return staleReport{
		Target:       target,
		Kind:         kind,
		Status:       status,
		Stale:        stale,
		Complete:     complete,
		Checked:      r.Checked,
		All:          all,
		Hidden:       r.Hidden,
		More:         r.More,
		AtLimit:      r.AtLimit,
		MissingHints: r.MissingHints,
		Outputs:      r.Outputs,
		Unresolved:   r.Unresolved,
		Warnings:     staleWarnings(target, kind, r),
	}
}

func (c *fileCall) listStale(ctx context.Context, d api.Drive, folder string, view staleView) error {
	r, err := history.StaleWith(ctx, d, history.StaleOptions{
		Folder: folder, Limit: staleLooked, All: view.all, RequireCoverage: view.report,
	})
	if err != nil {
		return about(orTop(folder), err)
	}
	if view.report {
		return c.printJSON(newStaleReport(orTop(folder), api.Folder, view.all, r))
	}
	for i, o := range r.Outputs {
		switch {
		case c.json:
			err = c.printJSON(o)
		case view.text:
			if i > 0 {
				fmt.Fprintln(c.env.Stdout)
			}
			err = c.handoff(ctx, d, o)
		default:
			head := oneLine(o.Entry.Path)
			if view.writer {
				head += fmt.Sprintf("  (%s, %s)", who(o.Commit.Actor), age(o.Commit.Time))
			}
			fmt.Fprintln(c.env.Stdout, head)
			for _, in := range o.Inputs {
				switch {
				case in.State == history.Current:
				case view.writer && in.State == history.Changed && in.Now != nil:
					fmt.Fprintf(c.env.Stdout, "    changed   %s  by %s\n", oneLine(in.Path), who(in.Now.Actor))
				default:
					c.showInput(in)
				}
			}
		}
		if err != nil {
			return err
		}
	}
	for _, w := range staleWarnings(orTop(folder), api.Folder, r) {
		fmt.Fprintln(c.env.Stderr, w)
	}
	if len(r.Outputs) == 0 && r.Hidden == 0 && !r.More && r.Checked && len(r.Unresolved) == 0 && !c.json {
		fmt.Fprintln(c.env.Stderr, "No changes found in the recorded inputs checked.")
	}
	return nil
}

func staleWarnings(target string, kind api.Kind, r history.StaleReport) []string {
	var warnings []string
	if r.More {
		warnings = append(warnings, "Not everything was checked. Name a folder to check less at once.")
	}
	if r.MissingHints {
		warnings = append(warnings, "This server could not identify every file's writer. Check each file by name with bonito stale --report.")
	}
	if r.Hidden > 0 {
		what := "changed inputs"
		if r.Hidden == 1 {
			what = "changed input"
		}
		warnings = append(warnings, fmt.Sprintf("Left out %d %s, counted separately for each output. Run bonito stale --all to review them.", r.Hidden, what))
	}
	if r.AtLimit {
		warnings = append(warnings, fmt.Sprintf("A commit reached the limit of %d recorded reads. Earlier reads may be missing. Check the original sources.", api.MaxReads))
	}
	if len(r.Unresolved) > 0 {
		for _, e := range r.Unresolved {
			warnings = append(warnings, history.RestoreNotice(e))
		}
	} else if !r.More && !r.MissingHints && !r.Checked {
		if kind == api.File {
			warnings = append(warnings, fmt.Sprintf("%s has no recorded inputs available to check.", oneLine(target)))
		} else {
			warnings = append(warnings, "No recorded inputs are available to check.")
		}
	}
	return warnings
}

func (c *fileCall) handoff(ctx context.Context, d api.Drive, o history.Origin) error {
	text, err := history.Handoff(ctx, d, o)
	if err != nil {
		return about(oneLine(o.Entry.Path), err)
	}
	_, err = io.WriteString(c.env.Stdout, text)
	return err
}
