package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/store"
)

func init() {
	register(Command{Name: "admin backup", Summary: "Copy everything on this computer's server to a folder", Run: adminBackup})
	register(Command{Name: "admin restore", Summary: "Make a server from a backup", Run: adminRestore})
	register(Command{Name: "admin verify", Summary: "Check that every version of every file is there", Run: adminVerify})
	register(Command{Name: "admin sign-in", Summary: "Sign this computer in to its own server again", Run: adminSignIn})
	register(Command{Name: "admin drives", Summary: "List all drives, their size and those deleted", Run: adminDrives})
	register(Command{Name: "admin limit", Summary: "Set how much a drive can hold", Run: adminLimit})
	register(Command{Name: "admin upload-limit", Summary: "Set how much each person can add in 24 hours", Run: adminUploadLimit})
	register(Command{Name: "admin undelete", Summary: "Bring a deleted drive back", Run: adminUndelete})
	register(Command{Name: "admin purge", Summary: "Remove a deleted drive for good", Run: adminPurge})
}

// onData parses a command on the data folder itself, which works also while its
// server runs. When s is nil the command returns err.
func onData(ctx context.Context, env Env, fs *flag.FlagSet, args []string, usage string, want int) (s dataStore, dir string, rest []string, err error) {
	data := fs.String("data", "", "the server's data `FOLDER` (default: the server of this computer)")
	rest, ok, err := parse(env, fs, args, usage, want)
	if !ok {
		return nil, "", nil, err
	}
	if dir, err = dataFolder(env, *data); err != nil {
		return nil, "", nil, err
	}
	s, err = attach(ctx, dir)
	return s, dir, rest, err
}

func adminBackup(ctx context.Context, env Env, args []string) error {
	fs := flags("admin backup")
	check := fs.Bool("check", false, "read the files already in the folder too, and copy damaged ones again")
	asJSON := fs.Bool("json", false, "print JSON")
	s, _, rest, err := onData(ctx, env, fs, args, "admin backup FOLDER", 1)
	if s == nil {
		return err
	}
	defer s.Close()
	to, err := filepath.Abs(rest[0])
	if err != nil {
		return err
	}
	done, err := s.Backup(ctx, to, *check)
	if copyStopped(ctx.Err(), err) {
		return errors.New("Stopped before the end. The folder still holds the earlier backup, if there was one. Run it again to go on.")
	} else if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(env.Stdout, done)
	}
	fmt.Fprintf(env.Stdout, "Backed up to %s, with %s of large files that were not there yet.\n", clean(to), store.Size(done.Bytes))
	fmt.Fprintln(env.Stderr, "The folder holds every file and the server's private key, so keep it private.")
	return nil
}

// A canceled read may be joined with a nil close error. Only offer a
// retry if every cause is cancellation, so rollback failures stay visible.
func copyStopped(canceled, err error) bool {
	if canceled == nil || err == nil {
		return false
	}
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		causes := e.Unwrap()
		for _, cause := range causes {
			if !copyStopped(canceled, cause) {
				return false
			}
		}
		return len(causes) != 0
	case interface{ Unwrap() error }:
		return copyStopped(canceled, e.Unwrap())
	default:
		// A response body can return the signal cause instead of ctx.Err().
		return errors.Is(err, canceled)
	}
}

func adminRestore(ctx context.Context, env Env, args []string) error {
	fs := flags("admin restore")
	data := fs.String("data", "", "the new data `FOLDER` (default: the server of this computer)")
	bucket := fs.String("bucket", "", "put large files in this empty S3 `BUCKET`, such as s3://name?region=eu-west-1")
	damaged := fs.Bool("damaged", false, "restore what is left of a damaged backup")
	endTokens := fs.Bool("end-tokens", false, "end every token of agents and sandboxes, and every link")
	endAll := fs.Bool("end-all", false, "also end every sign-in and invitation; everyone signs in again")
	rest, ok, err := parse(env, fs, args, "admin restore BACKUP", 1)
	if !ok {
		return err
	}
	dir, err := dataFolder(env, *data)
	if err != nil {
		return err
	}
	end := store.EndNothing
	if *endAll {
		end = store.EndAll
	} else if *endTokens {
		end = store.EndTokens
	}
	made, err := store.BackupTime(rest[0])
	if err != nil {
		return err
	}
	lost, err := store.Restore(ctx, rest[0], dir, store.RestoreOptions{Options: store.Options{Bucket: *bucket}, Damaged: *damaged, End: end})
	if copyStopped(ctx.Err(), err) {
		return errors.New("Stopped before the end. Run it again to restore everything.")
	} else if err != nil {
		return err
	}
	// Opening it upgrades the data of an older version.
	s, err := store.Open(dir, store.Options{})
	if err != nil {
		return err
	}
	defer s.Close()
	if err := os.WriteFile(filepath.Join(dir, signInFile), nil, 0o600); err != nil {
		return err
	}
	if lost == 0 {
		// The database is already installed. A late Ctrl-C cannot undo it.
		checked, err := s.Verify(context.WithoutCancel(ctx), false)
		if err != nil {
			return err
		}
		if err := report(env, checked); err != nil {
			return err
		}
	}
	fmt.Fprintf(env.Stdout, "Restored to %s.\n", clean(dir))
	program := self(env)
	if lost > 0 {
		loss := fmt.Sprintf("%d parts of files are lost.", lost)
		if lost == 1 {
			loss = "1 part of a file is lost."
		}
		verify := program + " admin verify"
		if *data != "" {
			verify += " --data " + quote(dir)
		}
		fmt.Fprintf(env.Stdout, "%s Run %s for details. Uploading a file again restores any missing parts it contained.\n", loss, verify)
	}
	fmt.Fprintf(env.Stdout, "The backup is from %s. %s\n", made.Format("2006-01-02 15:04 MST"), restoredAccess(end, program))
	if *data != "" {
		fmt.Fprintf(env.Stderr, "Start it: %s serve --data %s\nSign this computer in: %s admin sign-in --data %s\n", program, quote(dir), program, quote(dir))
	} else {
		fmt.Fprintf(env.Stderr, "Start it: %s up\nThat also signs this computer in.\n", program)
	}
	fmt.Fprintf(env.Stderr, "It is not shared with the network until you run %s share on.\n", program)
	return nil
}

// restoredAccess says what access came back with a backup.
func restoredAccess(end store.Ending, program string) string {
	switch end {
	case store.EndTokens:
		return fmt.Sprintf("Tokens of agents and sandboxes and all links are ended. Members, sign-ins and invitations removed since then are back. "+
			"Check %[1]s person list, %[1]s member list DRIVE, %[1]s token list and %[1]s invite list.", program)
	case store.EndAll:
		return fmt.Sprintf("Every sign-in, token, link and invitation is ended. People and members removed since then are back. "+
			"Check %[1]s person list and %[1]s member list DRIVE. %[1]s admin sign-in --as NAME signs in another person on this computer.", program)
	}
	return fmt.Sprintf("Access removed since then is back: members, sign-ins, tokens, invitations and links. "+
		"Check %[1]s person list, %[1]s member list DRIVE, %[1]s token list, %[1]s invite list and %[1]s link list. "+
		"To end access while restoring, restore into a new folder with --end-tokens or --end-all.", program)
}

func adminVerify(ctx context.Context, env Env, args []string) error {
	fs := flags("admin verify")
	quick := fs.Bool("quick", false, "do not read the content of every file")
	asJSON := fs.Bool("json", false, "print JSON")
	s, _, _, err := onData(ctx, env, fs, args, "admin verify", 0)
	if s == nil {
		return err
	}
	defer s.Close()
	checked, err := s.Verify(ctx, !*quick)
	if err != nil {
		return err
	}
	if *asJSON {
		if err := printJSON(env.Stdout, checked); err != nil {
			return err
		}
	}
	if err := report(env, checked); err != nil || *asJSON {
		return err
	}
	fmt.Fprintf(env.Stdout, "All good. Drives: %d. Versions of files and folders: %d. Blocks: %d.\n", checked.Drives, checked.Versions, checked.Blocks)
	return nil
}

func report(env Env, checked store.Checked) error {
	if len(checked.Problems) == 0 {
		return nil
	}
	for _, p := range checked.Problems {
		fmt.Fprintln(env.Stderr, clean(p))
	}
	return errors.New("Some data is damaged or missing. The lines above say which. Restore it from a backup with bonito admin restore.")
}

func adminSignIn(ctx context.Context, env Env, args []string) error {
	fs := flags("admin sign-in")
	who := fs.String("as", "", "`PERSON` to sign in as (default: the admin)")
	s, dir, _, err := onData(ctx, env, fs, args, "admin sign-in", 0)
	if s == nil {
		return err
	}
	defer s.Close()
	user, name, url, err := signInAs(ctx, env, s, dir, *who)
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, signInFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	fmt.Fprintf(env.Stdout, "Signed in to %s as %s. It is saved as %s.\n", url, clean(user.Name), clean(name))
	return nil
}

// signInAs makes a sign-in for the server that runs on the data folder and
// saves it. who is the admin if empty.
func signInAs(ctx context.Context, env Env, s dataStore, dir, who string) (user api.User, name, url string, err error) {
	people, err := s.People(ctx)
	if err != nil {
		return user, "", "", err
	}
	for _, p := range people {
		if who == "" && p.Admin || who != "" && (p.ID == who || p.Name == who) {
			user = p
			break
		}
	}
	if user.ID == "" {
		if who == "" {
			return user, "", "", errors.New("This server has no owner yet. Start it with bonito up.")
		}
		return user, "", "", api.Errorf(api.CodeNotFound, "Nobody called %q is on this server.", who)
	}
	run, on := running(ctx, dir)
	if !on {
		return user, "", "", errors.New("The server is not running. Start it with bonito up, then try again.")
	}
	token, err := s.Issue(ctx, user.ID, api.TokenRequest{Label: hostName(), Kind: api.DeviceToken})
	if err != nil {
		return user, "", "", err
	}
	if err := config.Update(env.Getenv, func(c *config.Config) error {
		for _, saved := range c.Servers {
			if saved.URL == run.URL {
				name = saved.Name
			}
		}
		name = cmp.Or(name, freeName(c, "local"))
		c.Set(config.Server{Name: name, URL: run.URL, Token: token.Secret})
		return nil
	}); err != nil {
		return user, "", "", err
	}
	return user, name, run.URL, nil
}

func adminDrives(ctx context.Context, env Env, args []string) error {
	fs := flags("admin drives")
	asJSON := fs.Bool("json", false, "print JSON")
	s, _, _, err := onData(ctx, env, fs, args, "admin drives", 0)
	if s == nil {
		return err
	}
	defer s.Close()
	drives, err := s.DriveUses(ctx)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(env.Stdout, drives)
	}
	if len(drives) == 0 {
		fmt.Fprintln(env.Stdout, "No drives.")
		return nil
	}
	rows := make([][]string, len(drives))
	for i, d := range drives {
		limit, state := "none", ""
		if d.Quota > 0 {
			limit = store.Size(d.Quota)
		}
		if d.Deleted != nil {
			state = "deleted " + age(*d.Deleted) + ", gone " + age(*d.Gone)
		}
		rows[i] = []string{d.Name, store.Size(d.Bytes), limit, d.ID, state}
	}
	return table(env.Stdout, []string{"NAME", "SIZE", "LIMIT", "ID", ""}, rows)
}

// oneDrive finds a drive of the server by id, or by name when only one has it.
func oneDrive(ctx context.Context, s dataStore, name string, deleted bool) (store.DriveUse, error) {
	drives, err := s.DriveUses(ctx)
	if err != nil {
		return store.DriveUse{}, err
	}
	var found []store.DriveUse
	for _, d := range drives {
		if (d.Deleted != nil) == deleted && (d.ID == name || d.Name == name) {
			found = append(found, d)
		}
	}
	kind := "drive"
	if deleted {
		kind = "deleted drive"
	}
	switch len(found) {
	case 0:
		return store.DriveUse{}, api.Errorf(api.CodeNotFound, "There is no %s called %s. bonito admin drives lists them all.", kind, name)
	case 1:
		return found[0], nil
	}
	return store.DriveUse{}, fmt.Errorf("Several drives are called %s. Use the id that bonito admin drives shows.", name)
}

func adminLimit(ctx context.Context, env Env, args []string) error {
	s, _, rest, err := onData(ctx, env, flags("admin limit"), args, "admin limit DRIVE SIZE|none", 2)
	if s == nil {
		return err
	}
	defer s.Close()
	limit := int64(0)
	if rest[1] != "none" {
		if limit, err = parseSize(rest[1]); err != nil {
			return err
		}
	}
	d, err := oneDrive(ctx, s, rest[0], false)
	if err != nil {
		return err
	}
	if err := s.SetQuota(ctx, d.ID, limit); err != nil {
		return err
	}
	if limit == 0 {
		fmt.Fprintf(env.Stdout, "%s has no limit now.\n", clean(d.Name))
	} else {
		fmt.Fprintf(env.Stdout, "%s can hold %s, with the earlier versions of its files. It holds %s now.\n", clean(d.Name), store.Size(limit), store.Size(d.Bytes))
	}
	return nil
}

func adminUploadLimit(ctx context.Context, env Env, args []string) error {
	s, _, rest, err := onData(ctx, env, flags("admin upload-limit"), args, "admin upload-limit SIZE|none", 1)
	if s == nil {
		return err
	}
	defer s.Close()
	limit := int64(0)
	if rest[0] != "none" {
		if limit, err = parseSize(rest[0]); err != nil {
			return err
		}
	}
	if err := s.SetUploadLimit(ctx, limit); err != nil {
		return err
	}
	if limit == 0 {
		fmt.Fprintln(env.Stdout, "Each person can add as much as they like now.")
	} else {
		fmt.Fprintf(env.Stdout, "Each person can add %s in 24 hours, with all their computers and agents together.\n", store.Size(limit))
	}
	return nil
}

func parseSize(s string) (int64, error) {
	number := strings.TrimSpace(strings.TrimSuffix(strings.ToUpper(s), "B"))
	times := 1.0
	if i := strings.IndexAny("KMGTP", number[max(0, len(number)-1):]); number != "" && i >= 0 {
		times, number = math.Pow10(3*(i+1)), strings.TrimSpace(number[:len(number)-1])
	}
	n, err := strconv.ParseFloat(number, 64)
	if err != nil || !(n*times >= 1) || n*times > 1<<62 {
		return 0, Usagef("a size looks like 500MB or 20GB, not %q.", s)
	}
	return int64(n * times), nil
}

func adminUndelete(ctx context.Context, env Env, args []string) error {
	s, _, rest, err := onData(ctx, env, flags("admin undelete"), args, "admin undelete DRIVE", 1)
	if s == nil {
		return err
	}
	defer s.Close()
	d, err := oneDrive(ctx, s, rest[0], true)
	if err != nil {
		return err
	}
	if err := s.Undelete(ctx, d.ID); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "%s is back, for everyone who was in it.\n", clean(d.Name))
	return nil
}

func adminPurge(ctx context.Context, env Env, args []string) error {
	fs := flags("admin purge")
	yes := fs.Bool("yes", false, "remove without asking")
	s, _, rest, err := onData(ctx, env, fs, args, "admin purge DRIVE", 1)
	if s == nil {
		return err
	}
	defer s.Close()
	d, err := oneDrive(ctx, s, rest[0], true)
	if err != nil {
		return err
	}
	if !*yes {
		if !isTerminal(env.Stdin) {
			return errors.New("Nothing was removed. There is nobody to ask, so add --yes.")
		}
		if ok, err := ask(ctx, env, fmt.Sprintf("Remove %s with its whole history? Nobody can bring it back.", clean(d.Name))); err != nil {
			return err
		} else if !ok {
			fmt.Fprintln(env.Stdout, "Nothing was removed.")
			return nil
		}
	}
	freed, later, err := s.Purge(ctx, d.ID)
	if err != nil {
		return err
	}
	if _, shared := s.(throughServer); shared {
		fmt.Fprintf(env.Stdout, "Removed %s for good, on all your computers. Its large files leave the shared storage in about 30 days.\n", clean(d.Name))
	} else if later {
		fmt.Fprintf(env.Stdout, "Removed %s for good. The server is freeing the space now.\n", clean(d.Name))
	} else {
		fmt.Fprintf(env.Stdout, "Removed %s for good. That freed %s.\n", clean(d.Name), store.Size(freed.Bytes))
	}
	return nil
}
