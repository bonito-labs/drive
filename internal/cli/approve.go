package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/config"
)

func init() {
	register(Command{Name: "approve", Summary: "Let a computer sign in, or a held change go ahead", Run: approve})
}

func approve(ctx context.Context, env Env, args []string) error {
	fs := flags("approve")
	server := fs.String("server", "", "the saved `server` to ask")
	yes := fs.Bool("yes", false, "approve without asking")
	list := fs.Bool("list", false, "print every file that a yes deletes, and decide nothing")
	refuse := fs.Bool("refuse", false, "say no: a held change is dropped and the files stay, also coming back in mounted folders; a computer is not let in")
	rest, ok, err := parse(env, fs, args, "approve [CODE | ID]", -1)
	if !ok {
		if err == nil {
			fmt.Fprintln(env.Stdout, "Without CODE or ID it lists what waits.")
		}
		return err
	}
	if len(rest) > 1 || len(rest) == 0 && (*yes || *refuse || *list) {
		return Usagef("type it as: bonito approve [CODE | ID], with --yes, --refuse or --list only after one of them")
	}
	if len(rest) == 0 {
		return listHolds(ctx, env, *server)
	}
	if err := noAgent(env); err != nil {
		return err
	}
	if *yes && *refuse || *list && (*yes || *refuse) {
		return Usagef("use only one of --yes, --refuse and --list.")
	}
	if *list {
		return listDeletes(ctx, env, *server, rest[0])
	}
	// Also a mistyped one, which is no sign-in code.
	if strings.HasPrefix(strings.ToLower(rest[0]), "hold") {
		return approveHold(ctx, env, *server, rest[0], *yes, *refuse)
	}
	if !*yes && !*refuse && !isTerminal(env.Stdin) {
		return errNobody
	}

	_, saved, err := openAccount(ctx, env, *server)
	if err != nil {
		return err
	}
	cfg := clientConfig(saved)
	asked, err := client.Device(ctx, cfg, rest[0])
	if err != nil {
		return err
	}
	if !*refuse {
		fmt.Fprintf(env.Stderr, "A computer asks to sign in as you:\n  Name:    %s\n  Address: %s\n  Asked:   %s\n",
			clean(asked.Label), clean(asked.Address), age(asked.Created))
	}
	allow := *yes
	if !*yes && !*refuse {
		if allow, err = ask(ctx, env, "Let it in?"); err != nil {
			return err
		}
	}
	if err := client.DecideDevice(ctx, cfg, rest[0], allow); err != nil {
		return err
	}
	if allow {
		fmt.Fprintf(env.Stdout, "Approved %s.\n", clean(asked.Label))
	} else {
		fmt.Fprintf(env.Stdout, "Refused %s.\n", clean(asked.Label))
	}
	return nil
}

var errNobody = errors.New("Nothing was approved. There is nobody to ask, so add --yes, or --refuse.")

func approveHold(ctx context.Context, env Env, server, id string, yes, refuse bool) error {
	d, hold, drive, err := findHold(ctx, env, server, id)
	if err != nil {
		return err
	}
	if refuse {
		if _, err := d.SettleHold(ctx, hold.ID, false, ""); err != nil {
			return err
		}
		if hold.Reason == api.HeldByRule {
			fmt.Fprintln(env.Stdout, "Refused. Nothing was changed.")
		} else {
			fmt.Fprintln(env.Stdout, "Kept the files.")
		}
		return nil
	}
	for again := false; ; again = true {
		shown, err := heldFor(ctx, d, hold.ID)
		if err != nil {
			return err
		}
		// Only who can decide is told what a yes does.
		if shown.Would == nil {
			back := ""
			if hold.Reason == api.HeldByRule {
				back = fmt.Sprintf(" To take back what you asked for: %s approve --refuse %s", self(env), clean(hold.ID))
			}
			return api.Errorf(api.CodeForbidden, "Only a person who may change this drive can decide this. To see what this access may of it: %s approve --list %s.%s", self(env), clean(hold.ID), back)
		}
		if shown.Mark == "" {
			return errors.New("The preview has no approval mark. Nothing was approved.")
		}
		if !yes && !isTerminal(env.Stdin) {
			return errNobody
		}
		if err := showHold(ctx, env.Stderr, d, shown, drive, self(env)); err != nil {
			return err
		}
		question, no := "Delete them?", "To keep the files"
		if hold.Reason == api.HeldByRule || shown.Would.Files <= 1 || shown.DeletedFoldersTruncated || movesToDeletedFolder(shown) {
			question, no = "Let it go ahead?", "To say no"
			if what := deleteTargets(shown); what != "" {
				question = fmt.Sprintf("Let it go ahead and delete %s?", what)
			}
			if nothingNow(shown) {
				question = "Close it without a change?"
			}
		}
		if !yes {
			if ok, err := ask(ctx, env, question); err != nil {
				return err
			} else if !ok {
				fmt.Fprintf(env.Stdout, "Still waiting. %s: bonito approve --refuse %s\n", no, clean(hold.ID))
				return nil
			}
		}
		result, err := d.SettleHold(ctx, hold.ID, true, shown.Mark)
		if api.CodeOf(err) == api.CodeStale && !yes {
			fmt.Fprintf(env.Stderr, "\nNothing was changed yet. What a yes would do is not the same any more. This is it now:\n\n")
			continue
		}
		if err != nil {
			return err
		}
		if err := sayDecided(env, shown, result); err != nil {
			return err
		}
		if again {
			if holds, err := d.Holds(ctx); err == nil && len(holds) > 0 {
				fmt.Fprintln(env.Stdout, "More waits for you. To see it: bonito approve")
			}
		}
		return nil
	}
}

// Each named folder includes its subtree. Older servers omit the names.
func deleteTargets(shown api.HeldDetail) string {
	if shown.Would == nil || nothingNow(shown) {
		return ""
	}
	var what []string
	if shown.Would.Files > 0 {
		what = append(what, countFiles(shown.Would.Files))
	}
	switch {
	case shown.DeletedFoldersTruncated:
		what = append(what, "folders, including others not shown")
	case len(shown.DeletedFolders) == 1 && movesToDeletedFolder(shown):
		what = append(what, "one or more folders")
	case len(shown.DeletedFolders) == 1:
		what = append(what, "the folder")
	case len(shown.DeletedFolders) > 1:
		what = append(what, "the folders")
	}
	return strings.Join(what, " and ")
}

// Never pair another request's sessions or review mark with a listed hold.
func heldFor(ctx context.Context, d api.Drive, id string) (api.HeldDetail, error) {
	shown, err := d.Held(ctx, id)
	if err != nil {
		return api.HeldDetail{}, err
	}
	if shown.Hold.ID != id {
		return api.HeldDetail{}, errors.New("The server returned a preview for a different request.")
	}
	return shown, nil
}

// Sessions are supplied by the writer. Omit recognizable Bonito credentials.
var sessionCredential = regexp.MustCompile(`(?i)bon_|bcp_|bearer\s`)

// A hold names the first request. The detail lists distinct commits, but an
// identical request from another session can share the first one's answer.
func holdSessions(h api.Hold, commits []api.HeldCommit) string {
	const limit = 5
	n := max(h.Commits, len(commits))
	first := h.Actor.Session
	if first == "" && len(commits) > 0 {
		first = commits[0].Actor.Session
	}
	seen := make(map[string]bool)
	partial := len(commits) < n
	var names []string
	add := func(s string) {
		if strings.TrimSpace(s) == "" || sessionCredential.MatchString(s) {
			partial = true
		} else if !seen[s] {
			seen[s] = true
			if len(names) < limit {
				names = append(names, visible(s))
			}
		}
	}
	add(first)
	for i := 1; i < len(commits); i++ {
		add(commits[i].Actor.Session)
	}
	if n <= 1 {
		if len(names) == 0 {
			return ""
		}
		return "  Session " + names[0] + " (first request). Identical requests share one decision.\n"
	}
	var out strings.Builder
	fmt.Fprintf(&out, "  One decision covers %d commits.\n", n)
	switch {
	case len(names) == 0:
		return out.String()
	case len(commits) == 0:
		fmt.Fprintf(&out, "  First session: %s\n", names[0])
	default:
		for _, name := range names {
			fmt.Fprintf(&out, "  Session %s\n", name)
		}
		if len(seen) > limit {
			fmt.Fprintf(&out, "  Showing %d of %d sessions.\n", limit, len(seen))
		}
		if partial {
			fmt.Fprintln(&out, "  Some commits have no session shown.")
		}
	}
	return out.String()
}

func showHold(ctx context.Context, w io.Writer, d api.Drive, shown api.HeldDetail, drive, program string) error {
	hold := shown.Hold
	sessions := holdSessions(hold, shown.Commits)
	if hold.Reason == api.HeldByRule {
		fmt.Fprintf(w, "%s wants to %s in %s, asked %s.\n%s%s", clean(hold.Actor.Label), wants(hold), clean(drive), age(hold.Created), sessions, byRule(hold))
		if err := showHeld(ctx, w, d, shown, false); err != nil {
			return err
		}
		if shown.Would != nil && shown.Would.Files > 0 {
			fmt.Fprintf(w, "\nIn all, a yes deletes %s:\n", countFiles(shown.Would.Files))
			showGoes(w, shown, shown.Would.Files, program)
		} else if shown.Would != nil && shown.Would.Kept > 0 {
			fmt.Fprintln(w)
			showKept(w, shown)
		}
	} else if nothingNow(shown) {
		fmt.Fprintf(w, "%s asked to delete from %s, %s.\n%s", clean(hold.Actor.Label), clean(drive), age(hold.Created), sessions)
		return showHeld(ctx, w, d, shown, true)
	} else {
		total := hold.Files
		if shown.Would != nil {
			total = shown.Would.Files
		}
		what, unnamed := countFiles(total), false
		if targets := deleteTargets(shown); total == 0 && targets != "" {
			what = targets
		} else if total == 0 && shown.Would != nil {
			what, unnamed = "files or folders", true
		}
		fmt.Fprintf(w, "%s wants to delete %s from %s, asked %s:\n%s", clean(hold.Actor.Label), what, clean(drive), age(hold.Created), sessions)
		showGoes(w, shown, total, program)
		if unnamed {
			fmt.Fprintln(w, "No files would be deleted now, but approving this may still delete folders.")
		}
		if err := showHeld(ctx, w, d, shown, true); err != nil {
			return err
		}
	}
	showDeletedFolders(w, shown)
	return nil
}

func showDeletedFolders(w io.Writer, shown api.HeldDetail) {
	if shown.Would == nil || nothingNow(shown) {
		return
	}
	if len(shown.DeletedFolders) > 0 {
		fmt.Fprintln(w, "These folders and their contents will go to the trash.")
		if movesToDeletedFolder(shown) {
			fmt.Fprintln(w, "Each folder path is listed once, even if different folders go to the trash at that path.")
		}
		for _, path := range shown.DeletedFolders {
			fmt.Fprintf(w, "  %s\n", visible(path))
		}
	}
	if shown.DeletedFoldersTruncated {
		fmt.Fprintln(w, "More folders will be deleted than the server shows here.")
	}
}

// showGoes names the files that a yes deletes, or their folders when there are many.
func showGoes(w io.Writer, shown api.HeldDetail, total int, program string) {
	files := shown.Goes
	if len(files) <= maxListed {
		for _, p := range files {
			fmt.Fprintf(w, "  %s\n", clean(p))
		}
	} else {
		if movesToDeletedFolder(shown) {
			fmt.Fprintln(w, "Counts group files by path at deletion time. Different folders can share a path.")
		}
		for _, f := range byFolder(files, maxFolders) {
			fmt.Fprintf(w, "  %s\n", f)
		}
	}
	if more := total - len(files); more > 0 {
		fmt.Fprintf(w, "  and %s more\n", countFiles(more))
	}
	showKept(w, shown)
	if len(files) > maxListed {
		fmt.Fprintf(w, "To see each of them: %s approve --list %s\n", program, clean(shown.Hold.ID))
	}
}

func showKept(w io.Writer, shown api.HeldDetail) {
	if shown.Would != nil && shown.Would.Kept > 0 {
		fmt.Fprintf(w, "Not deleted, as they changed or came there since: %s\n", countFiles(shown.Would.Kept))
	}
}

// sayDecided says what a yes did.
func sayDecided(env Env, shown api.HeldDetail, result api.HoldResult) error {
	hold := shown.Hold
	if hold.Reason == api.HeldByRule {
		if result.Applied == 0 {
			return Exit(ExitFailed, fmt.Errorf("Nothing was changed: something in it changed while it waited. %s is told, and can try again.", clean(hold.Actor.Label)))
		}
		fmt.Fprintln(env.Stdout, "Done. The change is in the drive.")
	} else if result.Files == 0 {
		if result.Applied == 0 && result.Stale > 0 {
			fmt.Fprintln(env.Stdout, "Closed. Nothing was changed.")
			return nil
		}
		if targets := deleteTargets(shown); result.Applied > 0 && targets != "" {
			fmt.Fprintf(env.Stdout, "Deleted %s. No files were deleted.\n", targets)
		} else if result.Applied > 0 {
			fmt.Fprintln(env.Stdout, "Approved. No files were deleted.")
		} else {
			fmt.Fprintln(env.Stdout, "Nothing was left to delete.")
		}
	}
	if result.Files > 0 {
		fmt.Fprintf(env.Stdout, "Deleted %s.\n", countFiles(result.Files))
	}
	if result.Kept > 0 && (result.Files > 0 || hold.Reason == api.HeldByRule) {
		fmt.Fprintf(env.Stdout, "Kept %s that changed since the delete was asked for.\n", countFiles(result.Kept))
	}
	if result.Stale > 0 {
		fmt.Fprintf(env.Stdout, "Some files changed while this waited, so %d commits were left out and those files are kept.\n", result.Stale)
	}
	return nil
}

// findHold looks through the drives of the saved servers, or of the one named.
func findHold(ctx context.Context, env Env, server, id string) (api.Drive, api.Hold, string, error) {
	var drive api.Drive
	var found api.Hold
	var name string
	err := eachHold(ctx, env, server, func(d api.Drive, h api.Hold, of string) {
		if h.ID == id {
			drive, found, name = d, h, of
		}
	})
	switch {
	case drive != nil:
		return drive, found, name, nil
	case err != nil:
		return nil, found, "", err
	}
	return nil, found, "", api.Errorf(api.CodeNotFound, "Nothing with that id is waiting. Someone may have decided it already. bonito approve lists what waits.")
}

func listHolds(ctx context.Context, env Env, server string) error {
	n := 0
	err := eachHold(ctx, env, server, func(d api.Drive, h api.Hold, drive string) {
		n++
		program := self(env)
		if h.Reason == api.HeldByRule {
			deletes := ""
			shown, err := heldFor(ctx, d, h.ID)
			if err == nil && shown.Would != nil && shown.Would.Files > 0 {
				deletes = "  It also deletes " + countFiles(shown.Would.Files) + ".\n"
			}
			fmt.Fprintf(env.Stdout, "%s wants to %s in %s, asked %s.\n%s%s%s  To look at it and decide: %s approve %s\n",
				clean(h.Actor.Label), wants(h), clean(drive), age(h.Created), holdSessions(h, shown.Commits), byRule(h), deletes, program, clean(h.ID))
			return
		}
		fmt.Fprintf(env.Stdout, "%s wants to delete %s from %s, asked %s.\n%s  A person who may change this drive decides.\n  To delete them: %s approve %s\n  To keep them:   %s approve --refuse %s\n",
			clean(h.Actor.Label), countFiles(h.Files), clean(drive), age(h.Created), holdSessions(h, nil), program, clean(h.ID), program, clean(h.ID))
	})
	if err != nil {
		return err
	}
	if n == 0 {
		fmt.Fprintln(env.Stdout, "Nothing waits for approval. To let a computer sign in, run bonito approve CODE with the code it shows.")
	}
	return nil
}

// eachHold calls found for everything that waits, or in the shell of a connected
// agent for what waits of its own. A server that cannot be asked is reported after
// the others were.
func eachHold(ctx context.Context, env Env, server string, found func(api.Drive, api.Hold, string)) error {
	agent, access, c, err := connectedAgent(env)
	if err == nil && agent == "" {
		c, err = config.Load(env.Getenv)
	}
	if err != nil {
		return err
	}
	servers := c.Servers
	if agent != "" {
		servers = []config.Server{access.current(c)}
	} else if server != "" || len(servers) == 0 || env.Getenv("BONITO_URL") != "" {
		_, saved, err := openAccount(ctx, env, server)
		if err != nil {
			return err
		}
		servers = []config.Server{saved}
	}
	var failed error
	for _, s := range servers {
		account := dial(s, session(env))
		drives, err := account.Drives(ctx)
		if err != nil {
			failed = err
			continue
		}
		for _, info := range drives {
			d, err := account.Open(ctx, info.ID)
			if err != nil {
				return err
			}
			holds, err := d.Holds(ctx)
			if err != nil {
				return err
			}
			for _, h := range holds {
				found(d, h, info.Name)
			}
		}
	}
	return failed
}

func countFiles(n int) string {
	if n == 1 {
		return "1 file"
	}
	return fmt.Sprintf("%d files", n)
}

// confirm asks a yes or no question of a person at a terminal.
func confirm(env Env, question string) (bool, error) {
	fmt.Fprintf(env.Stderr, "%s [y/N] ", question)
	typed, err := bufio.NewReader(env.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	answer := strings.ToLower(strings.TrimSpace(typed))
	return answer == "y" || answer == "yes", nil
}

// ask is confirm that Ctrl-C ends, which does not end a read by itself.
func ask(ctx context.Context, env Env, question string) (bool, error) {
	type answer struct {
		yes bool
		err error
	}
	answered := make(chan answer, 1)
	// The prompt is written here, so that the goroutine only reads and Stderr
	// has one writer.
	fmt.Fprintf(env.Stderr, "%s [y/N] ", question)
	quiet := env
	quiet.Stderr = io.Discard
	go func() {
		yes, err := confirm(quiet, question)
		answered <- answer{yes, err}
	}()
	select {
	case a := <-answered:
		return a.yes, a.err
	case <-ctx.Done():
		fmt.Fprintln(env.Stderr)
		return false, errors.New("Stopped. Nothing was changed.")
	}
}
