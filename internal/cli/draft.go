package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/history"
	"github.com/bonito-labs/drive/internal/names"
)

const draftUsage = `
DRAFT is a name, such as cleanup, with --drive if you have several drives. It can
also be team/cleanup, or the id of the draft. In every other command you can use
team/cleanup in place of a drive.

`

func init() {
	registerFiles("draft", "Work on a copy, and decide later what goes into the drive", `Usage: bonito draft COMMAND

  bonito draft new cleanup          make a draft, where nothing changes the drive
  bonito ls --drive team/cleanup    work in it with any command
  bonito draft show cleanup         see what is different
  bonito draft ask cleanup --seq N --round N
                                    ask for review using the numbers from show
  bonito draft accept cleanup       put that into the drive, as one commit
  bonito draft drop cleanup         throw it away
  bonito draft list                 list the drafts of a drive

To let an agent work in a draft and nowhere else:
  bonito token create --label NAME --drive team/cleanup

`, func(*flag.FlagSet) fileRun {
		return func(_ context.Context, c *fileCall, args []string) error {
			if len(args) > 0 {
				return Usagef("there is no %q. Run bonito draft --help.", oneLine(args[0]))
			}
			return Usagef("say what to do: new, list, show, ask, update, accept, drop or reopen.")
		}
	})
	registerFiles("draft new", "Make a draft of a drive or a folder", `Usage: bonito draft new NAME [FOLDER]

  bonito draft new cleanup
  bonito draft new "new prices" sales/2027

A draft starts as the drive is now, or as one folder of it. Work in it changes
nothing in the drive until a person accepts it.

`, func(*flag.FlagSet) fileRun {
		return func(ctx context.Context, c *fileCall, args []string) error {
			if len(args) < 1 || len(args) > 2 {
				return Usagef("give a name, and a folder if it is about only one.")
			}
			folder := ""
			if len(args) == 2 {
				if err := c.paths(ctx, &args[1]); err != nil {
					return err
				}
				var err error
				if folder, err = drivePath(args[1]); err != nil {
					return err
				}
			}
			a, info, err := findAsCaller(ctx, c.env, c.drive)
			if err != nil {
				return err
			}
			on, err := draftsOf(a)
			if err != nil {
				return err
			}
			d, err := on.CreateDraft(ctx, info.ID, api.DraftRequest{Name: args[0], Folder: folder})
			if err != nil {
				return err
			}
			if c.json {
				return c.printJSON(d)
			}
			name, err := c.fullName(info.Name + "/" + d.Name)
			if err != nil {
				return err
			}
			fmt.Fprintf(c.env.Stdout, "Made the draft %s of %s (%s).\nWork in it with --drive %s, then run: bonito draft show %s\n",
				oneLine(d.Name), oneLine(info.Name), d.ID, quote(name), quote(name))
			if canMount {
				fmt.Fprintf(c.env.Stdout, "To have it as a folder: bonito mount %s\n", quote(name))
			}
			return nil
		}
	})
	registerFiles("draft list", "List the drafts of a drive", `Usage: bonito draft list [--dropped]

  --dropped     list those that were dropped and can still be brought back
`, func(flags *flag.FlagSet) fileRun {
		dropped := flags.Bool("dropped", false, "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			if len(args) > 0 {
				return Usagef("it takes no path. Use --drive to name the drive.")
			}
			a, info, err := findAsCaller(ctx, c.env, c.drive)
			if err != nil {
				return err
			}
			on, err := draftsOf(a)
			if err != nil {
				return err
			}
			all, err := on.Drafts(ctx, info.ID)
			if err != nil {
				return err
			}
			rows := [][]string{}
			for _, d := range all {
				if (d.Dropped != nil) != *dropped {
					continue
				}
				if c.json {
					if err := c.printJSON(d); err != nil {
						return err
					}
				}
				folder, when := "all", age(d.Worked)
				if d.Folder != "" {
					folder = d.Folder
				}
				if d.Dropped != nil {
					rows = append(rows, []string{d.Name, folder, who(d.Creator), age(*d.Dropped), d.ID})
				} else {
					changes := counted(d.Changes, "change")
					if d.Asked != nil {
						changes += ", review requested"
					}
					rows = append(rows, []string{d.Name, changes, folder, who(d.Creator), when, d.ID})
				}
			}
			switch {
			case c.json:
				return nil
			case len(rows) == 0 && *dropped:
				fmt.Fprintln(c.env.Stderr, "No dropped drafts can be brought back.")
				return nil
			case len(rows) == 0:
				fmt.Fprintln(c.env.Stderr, "No drafts. Run bonito draft new NAME to make one.")
				return nil
			case *dropped:
				return table(c.env.Stdout, []string{"NAME", "FOLDER", "MADE BY", "DROPPED", "ID"}, rows)
			}
			return table(c.env.Stdout, []string{"NAME", "DIFFERENT", "FOLDER", "MADE BY", "LAST CHANGED", "ID"}, rows)
		}
	})
	registerFiles("draft show", "Show what a draft would change", `Usage: bonito draft show [--diff] [DRAFT]

If you made the draft, use the seq and round shown here with bonito draft ask.

  --diff        show the changed lines too
`+draftUsage, func(flags *flag.FlagSet) fileRun {
		diff := flags.Bool("diff", false, "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			on, info, err := c.draft(ctx, args)
			if err != nil {
				return err
			}
			r, err := on.ReviewDraft(ctx, info.ID)
			if err != nil {
				return err
			}
			if *diff {
				return c.showDraftDiff(ctx, on, r)
			}
			if c.json {
				return c.printJSON(struct {
					api.DraftReview
					Round int64 `json:"round"`
				}{r, r.Round})
			}
			c.showReview(c.env.Stdout, r, len(r.Changed))
			if r.Behind > 0 {
				fmt.Fprintf(c.env.Stderr, "The drive has %s that the draft does not have yet. To bring them in: bonito draft update %s\n", counted(int(r.Behind), "newer commit"), r.ID)
			}
			return nil
		}
	})
	registerFiles("draft ask", "Ask for a review of your draft", `Usage: bonito draft ask [DRAFT] --seq N --round N

Run bonito draft show first. Use both numbers from the version you reviewed.
Only the creator can ask. Asking does not change any files.
Omit DRAFT when --drive already names it.

  --seq N       the draft's sequence number
  --round N     the review round, starting at 0
`+draftUsage, func(flags *flag.FlagSet) fileRun {
		seq := flags.Int64("seq", -1, "")
		round := flags.Int64("round", -1, "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			if *seq < 0 || *round < 0 {
				return Usagef("use --seq and --round from bonito draft show.")
			}
			on, info, err := c.draft(ctx, args)
			if err != nil {
				return err
			}
			asker, ok := on.(api.DraftAsker)
			if !ok {
				return errors.New("This server does not support review requests.")
			}
			if err := asker.AskDraft(ctx, info.ID, api.AskRequest{Seq: *seq, Round: *round}); err != nil {
				return err
			}
			if c.json {
				return c.printJSON(map[string]any{"id": info.ID, "seq": *seq, "round": *round, "asked": true})
			}
			fmt.Fprintf(c.env.Stdout, "Asked for a review of %s.\n", oneLine(info.Name))
			return nil
		}
	})
	registerFiles("draft update", "Bring what happened on the drive into a draft", `Usage: bonito draft update DRAFT

Edits to different places of a file are merged. Where the draft and the drive
changed the same lines, the file keeps what the draft says, and what the drive
says is put beside it.
`+draftUsage, func(*flag.FlagSet) fileRun {
		return func(ctx context.Context, c *fileCall, args []string) error {
			on, info, err := c.draft(ctx, args)
			if err != nil {
				return err
			}
			r, err := on.UpdateDraft(ctx, info.ID)
			if err != nil {
				return err
			}
			if c.json {
				if err := c.printJSON(r); err != nil {
					return err
				}
			} else {
				fmt.Fprintf(c.env.Stdout, "%s has everything from the drive up to commit %d.\n", oneLine(r.Name), r.Base)
			}
			var open []api.DraftChange
			for _, change := range r.Changed {
				if change.Conflict != nil {
					open = append(open, change)
				}
			}
			if len(open) > 0 {
				if !c.json {
					c.showChanges(c.env.Stdout, open, len(open))
				}
				return Exit(ExitConflict, nil)
			}
			return nil
		}
	})
	registerFiles("draft accept", "Put a draft into its drive", `Usage: bonito draft accept DRAFT [PATH...] [--review FILE] [--yes]

  bonito draft accept cleanup
  bonito draft accept cleanup docs/plan.md

By default it updates the draft, shows what will change and asks first. Then
all of it is one commit, which bonito undo can take back. With PATH only those
files and folders are accepted, and the rest stays in the draft.

To pin a review, save it somewhere only you can change it.
  bonito draft show cleanup --json > review.json

After checking review.json, accept all changes or name the paths you want.
  bonito draft accept cleanup docs/plan.md --review review.json --yes --json

  --review FILE use a saved draft show --json review (up to 64 MiB) without updating.
                A stale review exits 4. Update if needed and review again.
                A partial acceptance also exits 4. With --json, check the
                receipt for the commit and the changes left in the draft.
  -m MESSAGE    say why
  --yes         do not ask
`+draftUsage, func(flags *flag.FlagSet) fileRun {
		message := flags.String("m", "", "")
		yes := flags.Bool("yes", false, "")
		var review string
		flags.Func("review", "", func(file string) error {
			if file == "" || review != "" {
				return errors.New("give one review file from bonito draft show --json")
			}
			review = file
			return nil
		})
		return func(ctx context.Context, c *fileCall, args []string) error {
			if len(args) == 0 {
				return Usagef("say which draft. bonito draft list shows them.")
			}
			if !*yes && !isTerminal(c.env.Stdin) {
				return errors.New("Nothing was accepted. There is nobody to ask, so add --yes.")
			}
			on, info, err := c.draft(ctx, args[:1])
			if err != nil {
				return err
			}
			if err := c.draftPaths(ctx, info, args[1:]); err != nil {
				return err
			}
			again := cmp.Or(c.takeBackDrive(info.Draft), quote(info.Draft))
			paths, err := drivePaths(args[1:])
			if err != nil {
				return err
			}
			r, err := reviewForAccept(ctx, on, info, review)
			if err != nil {
				return err
			}
			picked, only, err := pickChanges(r.Changed, paths)
			if err != nil {
				return err
			}
			if len(picked) == 0 {
				fmt.Fprintf(c.env.Stderr, "Nothing in %s is different from the drive.\n", oneLine(r.Name))
				return nil
			}
			if !*yes {
				c.showChanges(c.env.Stderr, picked, 20)
				if files, folders := deletedFiles(picked); files > 0 && (folders || len(picked) > 20) {
					fmt.Fprintf(c.env.Stderr, "In all, this deletes %s.\n", counted(files, "file"))
				}
				if ok, err := ask(ctx, c.env, "Put this into the drive?"); err != nil || !ok {
					fmt.Fprintln(c.env.Stderr, "Nothing was accepted.")
					return err
				}
			}
			done, err := on.AcceptDraft(ctx, info.ID, api.AcceptRequest{Key: api.NewKey(), Seq: r.Seq, Base: r.Base, Only: only, Message: *message, Opening: r.Opening})
			if err != nil {
				return err
			}
			if c.json {
				if err := c.printJSON(done); err != nil {
					return err
				}
			} else if done.Seq > 0 {
				fmt.Fprintf(c.env.Stdout, "Accepted %s in commit %d. To take that back: bonito undo %d --drive %s\n",
					counted(done.Accepted, "change"), done.Seq, done.Seq, again)
			}
			if len(done.Left) == 0 {
				return nil
			}
			if !c.json {
				c.showLeft(ctx, on, info.ID, done.Left)
			}
			return Exit(ExitConflict, nil)
		}
	})
	registerFiles("draft drop", "Throw a draft away", `Usage: bonito draft drop DRAFT

It can be brought back for 30 days.
`+draftUsage, func(*flag.FlagSet) fileRun {
		return func(ctx context.Context, c *fileCall, args []string) error {
			on, info, err := c.draft(ctx, args)
			if err != nil {
				return err
			}
			parent := cmp.Or(c.takeBackDrive(info.Draft), quote(info.Draft))
			where := ""
			if c.env.Getenv("BONITO_TOKEN") != "" || len(agentsHere(c.env)) > 0 {
				// A sandbox can drop a draft, but only a person can reopen it.
				if me, err := on.(api.Account).Me(ctx); err == nil && me.Token.Kind != api.DeviceToken {
					where = ", run this on a computer signed in to this server"
				}
			}
			if err := on.DropDraft(ctx, info.ID); err != nil {
				return err
			}
			fmt.Fprintf(c.env.Stderr, "Dropped %s. To bring it back within 30 days%s: bonito draft reopen %s --drive %s\n", oneLine(info.Name), where, quote(info.ID), parent)
			return nil
		}
	})
	registerFiles("draft reopen", "Bring back a draft that was dropped", `Usage: bonito draft reopen DRAFT

Give the ID from bonito draft list --dropped, or a name such as team/cleanup.
A name brings back the newest dropped draft with that name. An ID beginning
with dft_ selects only that draft.

`, func(*flag.FlagSet) fileRun {
		return func(ctx context.Context, c *fileCall, args []string) error {
			if len(args) != 1 {
				return Usagef("say which draft. bonito draft list --dropped shows them.")
			}
			name := args[0]
			if i := strings.LastIndexByte(name, '/'); i >= 0 && c.drive == "" {
				c.drive, name = name[:i], name[i+1:]
			}
			a, info, err := findAsCaller(ctx, c.env, c.drive)
			if err != nil {
				return err
			}
			on, err := draftsOf(a)
			if err != nil {
				return err
			}
			all, err := on.Drafts(ctx, info.ID)
			if err != nil {
				return err
			}
			// As in draft(), never interpret a receipt ID as a display name,
			// even after the original draft was reopened or purged.
			byID := strings.HasPrefix(name, "dft_")
			for _, d := range all { // the newest first
				if d.Dropped != nil && (d.ID == name || !byID && names.Fold(d.Name) == names.Fold(name)) {
					if err := on.ReopenDraft(ctx, d.ID); err != nil {
						return err
					}
					fmt.Fprintf(c.env.Stderr, "%s is back.\n", oneLine(d.Name))
					return nil
				}
			}
			parent := cmp.Or(c.takeBackDrive(info.ID), quote(info.ID))
			return api.Errorf(api.CodeNotFound, "There is no dropped draft %q. bonito draft list --dropped --drive %s shows them.", name, parent)
		}
	})
}

// fullName puts the server in front of the name of a draft if it would not be
// found without.
func (c *fileCall) fullName(draft string) (string, error) {
	saved, err := config.Load(c.env.Getenv)
	if err != nil {
		return "", err
	}
	on, _, err := saved.Pick(c.drive)
	if err != nil {
		return "", err
	}
	if found, name, err := saved.Pick(draft); on.Name != "" && (err != nil || found.URL != on.URL || name != draft) {
		return on.Name + "/" + draft, nil
	}
	return draft, nil
}

func draftsOf(a api.Account) (api.Drafts, error) {
	d, ok := a.(api.Drafts)
	if !ok {
		return nil, errors.New("This server does not keep drafts.")
	}
	return d, nil
}

// draft finds the one that is named, or the one that --drive is.
func (c *fileCall) draft(ctx context.Context, args []string) (api.Drafts, api.DriveInfo, error) {
	var info api.DriveInfo
	if len(args) > 1 {
		return nil, info, Usagef("name one draft.")
	}
	apart := false // the drive and the draft are named apart
	if len(args) == 1 {
		apart = !strings.HasPrefix(args[0], "dft_") && !strings.Contains(args[0], "/")
		if !apart {
			c.drive = args[0]
		}
	}
	a, info, err := findAsCaller(ctx, c.env, c.drive)
	if err != nil {
		return nil, info, err
	}
	on, err := draftsOf(a)
	if err != nil {
		return nil, info, err
	}
	if apart && names.Fold(info.Name) != names.Fold(args[0]) || apart && info.Draft == "" {
		d, err := a.Open(ctx, info.ID+"/"+args[0])
		if api.CodeOf(err) == api.CodeNotFound {
			return nil, info, api.Errorf(api.CodeNotFound, "%s has no draft called %q. bonito draft list shows them.", info.Name, args[0])
		} else if err != nil {
			return nil, info, err
		}
		if info, err = d.Info(ctx); err != nil {
			return nil, info, err
		}
	}
	if info.Draft == "" {
		return nil, info, Usagef("say which draft. bonito draft list shows them.")
	}
	return on, info, nil
}

// reviewForAccept never updates a pinned draft. Even a drive commit that
// has not reached the draft yet can change what an update would publish.
func reviewForAccept(ctx context.Context, on api.Drafts, info api.DriveInfo, file string) (api.DraftReview, error) {
	if file == "" {
		return on.UpdateDraft(ctx, info.ID)
	}
	var saved api.DraftReview
	data, err := readReview(file, nil)
	if err != nil {
		return api.DraftReview{}, err
	}
	// Zero is a valid sequence, base and round. Require all three explicitly.
	saved.Seq, saved.Base, saved.Round = -1, -1, -1
	if json.Unmarshal(data, &saved) != nil || saved.ID == "" || saved.Drive == "" || saved.Opening == "" ||
		saved.Seq < 0 || saved.Base < 0 || saved.Round < 0 || saved.Changed == nil {
		return api.DraftReview{}, Usagef("--review needs the complete output of bonito draft show --json from someone who can accept the draft.")
	}
	if saved.ID != info.ID || saved.Drive != info.Draft {
		return api.DraftReview{}, api.Errorf(api.CodeStale, "That review is for a different draft. Run bonito draft show again.")
	}
	now, err := on.ReviewDraft(ctx, info.ID)
	if err != nil {
		return api.DraftReview{}, err
	}
	if now.Opening == "" {
		return api.DraftReview{}, api.Errorf(api.CodeForbidden, "This server did not provide an opening for this account. Only a person who can accept the draft can use --review.")
	}
	if now.ID != saved.ID || now.Drive != saved.Drive || now.Opening != saved.Opening || now.Round != saved.Round ||
		now.Seq != saved.Seq || now.Base != saved.Base || now.Behind != 0 || saved.Behind != 0 ||
		!reflect.DeepEqual(now.Changed, saved.Changed) {
		return api.DraftReview{}, api.Errorf(api.CodeStale, "This review is out of date. Update the draft if needed, then review it again with bonito draft show --json.")
	}
	// Resolve paths only against the verified changes. AcceptDraft checks
	// the same seq, base, opening and selected entry IDs if a writer races us.
	return now, nil
}

// pickChanges returns the changes in some paths, and their ids. Without paths it is all of them.
func pickChanges(all []api.DraftChange, paths []string) ([]api.DraftChange, []string, error) {
	if len(paths) == 0 {
		return all, nil, nil
	}
	var picked []api.DraftChange
	var only []string
	found := make([]bool, len(paths))
	for _, change := range all {
		in := false
		for i, p := range paths {
			if names.Within(change.Entry.Path, p) || change.Was != nil && names.Within(change.Was.Path, p) {
				in, found[i] = true, true
			}
		}
		if in {
			picked, only = append(picked, change), append(only, change.Entry.ID)
		}
	}
	for i, ok := range found {
		if !ok {
			return nil, nil, api.Errorf(api.CodeNotFound, "Nothing at %s is different from the drive.", orTop(paths[i]))
		}
	}
	return picked, only, nil
}

func (c *fileCall) showReview(w io.Writer, r api.DraftReview, most int) {
	about := ""
	if r.Folder != "" {
		about = ", about " + oneLine(r.Folder)
	}
	fmt.Fprintf(w, "%s%s, made by %s, last changed %s, %s\n", oneLine(r.Name), about, who(r.Creator), age(r.Worked), counted(r.Changes, "change"))
	c.showChanges(w, r.Changed, most)
	switch {
	case r.Asked != nil:
		fmt.Fprintf(w, "%s asked for a review of seq %d, round %d.\n", who(r.Asked.By), r.Seq, r.Round)
	case r.Changes > 0:
		id, err := c.fullName(r.ID)
		if err != nil {
			id = r.ID
		}
		fmt.Fprintf(w, "If you made this draft, ask for review with\n  bonito draft ask %s --seq %d --round %d\n", quote(id), r.Seq, r.Round)
	}
}

func (c *fileCall) showChanges(w io.Writer, all []api.DraftChange, most int) {
	for i, change := range all {
		if i == most {
			fmt.Fprintf(w, "    and %d more. bonito draft show lists all.\n", len(all)-most)
			hidden := 0
			for _, extra := range all[i:] {
				if extra.Conflict == nil && extra.Reason == "" && changesRunPermission(extra) {
					hidden++
				}
			}
			if hidden > 0 {
				fmt.Fprintf(w, "    Run permission changes for %s.\n", counted(hidden, "more file"))
			}
			break
		}
		fmt.Fprintf(w, "    %-9s %s\n", changeVerb(change), changePlace(change))
		if note := runsNote(change); note != "" {
			fmt.Fprintf(w, "              %s\n", note)
		}
		if change.Reason != "" {
			fmt.Fprintf(w, "              %s\n", oneLine(change.Reason))
		}
		if change.Conflict != nil {
			fmt.Fprintf(w, "              %s\n", draftCopyNote(change))
		}
	}
}

// Was describes the reviewed drive version. A conflict copy can be edited.
func changesRunPermission(c api.DraftChange) bool {
	return c.Entry.Kind == api.File && c.Kind != api.OpDelete && c.Entry.Exec != (c.Was != nil && c.Was.Exec)
}

func runsNote(c api.DraftChange) string {
	if !changesRunPermission(c) {
		return ""
	}
	if c.Conflict != nil {
		if c.Was == nil {
			return "The draft's file can be run as a program."
		}
		if c.Entry.Exec {
			return "The draft's file can be run as a program. The reviewed drive version cannot."
		}
		return "The reviewed drive version can be run as a program. The draft's cannot."
	}
	note := "On accept, it can no longer be run as a program."
	if c.Entry.Exec {
		note = "On accept, it can be run as a program."
	}
	if c.Was != nil && c.Was.CID == c.Entry.CID {
		note += " Its content stays the same."
	}
	return note
}

func draftCopyNote(c api.DraftChange) string {
	p := oneLine(c.Conflict.Path)
	if c.Was == nil {
		return "The other copy is in " + p
	}
	if c.Was.CID == c.Conflict.CID && c.Was.Exec == c.Conflict.Exec {
		return "The reviewed drive version is in " + p
	}
	if c.Conflict.Exec {
		return "The edited copy is in " + p + ". It can be run as a program."
	}
	return "The edited copy is in " + p + ". It cannot be run as a program."
}

func changeVerb(c api.DraftChange) string {
	if c.Conflict != nil {
		return "conflict"
	}
	change := api.Change{Kind: c.Kind}
	if c.Was != nil {
		change.PrevRev = 1
	}
	return verb(change)
}

func changePlace(c api.DraftChange) string {
	p := oneLine(c.Entry.Path)
	if c.Was != nil && c.Was.Path != c.Entry.Path {
		p = oneLine(c.Was.Path) + " -> " + p
	}
	if c.Entry.Kind == api.Folder {
		p += "/"
	}
	if c.Files > 0 {
		p += " with " + counted(c.Files, "file")
	}
	return p
}

// deletedFiles is how many files the changes delete, and whether a folder is among them.
func deletedFiles(all []api.DraftChange) (files int, folders bool) {
	for _, c := range all {
		switch {
		case c.Kind != api.OpDelete:
		case c.Entry.Kind == api.File:
			files++
		default:
			files, folders = files+c.Files, true
		}
	}
	return files, folders
}

func (c *fileCall) showDraftDiff(ctx context.Context, on api.Drafts, r api.DraftReview) error {
	a := on.(api.Account)
	draft, err := a.Open(ctx, r.ID)
	if err != nil {
		return err
	}
	drive, err := a.Open(ctx, r.Drive)
	if api.CodeOf(err) == api.CodeNotFound {
		drive = nil
	} else if err != nil {
		return err
	}
	all, err := history.DiffDraft(ctx, drive, draft, r.Changed)
	if err != nil {
		return err
	}
	if !c.json {
		// DiffDraft returns files in review order. Its line and binary summaries
		// do not describe permission changes that accompany an edit or a move.
		for i, change := range r.Changed {
			f := &all[i]
			if note := runsNote(change); note != "" {
				if f.Kind == history.SameDiff && change.Was != nil && change.Was.Path == change.Entry.Path {
					f.Summary = note
				} else {
					f.Summary += " " + note
				}
			}
			if change.Conflict != nil {
				f.Summary += " " + draftCopyNote(change)
			}
		}
	}
	return c.showDiffs(all)
}

func counted(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}

// showLeft lists what an accept did not take. What an update brought back is in
// the draft as it is on the drive, so it cannot be said to stay there.
func (c *fileCall) showLeft(ctx context.Context, on api.Drafts, draft string, left []api.DraftChange) {
	stay, back := left, []api.DraftChange(nil)
	if now, err := on.ReviewDraft(ctx, draft); err == nil {
		stay = nil
		for _, change := range left {
			if slices.ContainsFunc(now.Changed, func(is api.DraftChange) bool { return is.Entry.ID == change.Entry.ID }) {
				stay = append(stay, change)
			} else {
				back = append(back, change)
			}
		}
	}
	for _, part := range []struct {
		head    string
		changes []api.DraftChange
	}{{"These stay in the draft:", stay}, {"These were not accepted, and the draft now has them as the drive does:", back}} {
		if len(part.changes) > 0 {
			fmt.Fprintln(c.env.Stdout, part.head)
			c.showChanges(c.env.Stdout, part.changes, len(part.changes))
		}
	}
}
