package cli

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/cloud"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/remote"
	"github.com/bonito-labs/drive/internal/server"
	"github.com/bonito-labs/drive/internal/store"
)

func init() {
	register(Command{Name: "cloud connect", Summary: "Keep your drives in your Supabase project, for all your computers", Run: cloudConnect})
	register(Command{Name: "cloud status", Summary: "Show whether this computer is up to date with your others", Run: cloudStatus})
	register(Command{Name: "cloud disconnect", Summary: "Keep a copy here and stop using the project", Run: cloudDisconnect})
}

const (
	cloudLock  = "cloud.lock"
	giveUpWait = 15 * time.Second
	// Whoever had the key could write anything, a sign-in included.
	otherSignIns = "If someone else had the old key, they can have made a sign-in that still works. Also remove sign-ins you do not know: bonito token list, then bonito token revoke ID. Look for people you do not know with bonito member list."
	keepKey      = "Anyone with that key can read and change everything in the project, so use it only on your own computers."
)

// cloudHere is the data folder of this computer while it is connected or
// disconnected.
type cloudHere struct {
	env       Env
	home, dir string
	lock      *os.File
	was       bool // its server ran
}

func openCloudHere(env Env, data string) (*cloudHere, error) {
	if err := noAgent(env); err != nil {
		return nil, err
	}
	if managed() {
		return nil, errors.New("Bonito runs as a service on this computer. Cloud storage is for the computers of one person, without a server.")
	}
	dir, err := dataFolder(env, data)
	if err != nil {
		return nil, err
	}
	home, err := configDir(env)
	if err != nil {
		return nil, err
	}
	c := &cloudHere{env: env, home: home, dir: dir}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := c.take(); err != nil {
		return nil, err
	}
	// What an earlier command left half done is only a matter of this disk.
	if err := cloud.Finish(dir); err != nil {
		c.free()
		return nil, err
	}
	return c, nil
}

func (c *cloudHere) take() (err error) {
	if c.lock, err = tryLock(filepath.Join(c.dir, cloudLock)); err != nil {
		return errors.New("Another bonito cloud command is at work on this computer. Wait until it is done.")
	}
	return nil
}

func (c *cloudHere) free() {
	if c.lock != nil {
		c.lock.Close()
		c.lock = nil
	}
}

// stop ends the server, and keeps others from starting one until release.
func (c *cloudHere) stop(ctx context.Context) (release func(), err error) {
	_, c.was = running(ctx, c.dir)
	if c.was {
		quiet := c.env
		quiet.Stdout = io.Discard
		if err := down(ctx, quiet, []string{"--data", c.dir}); err != nil {
			return nil, err
		}
	}
	lock, err := waitLock(filepath.Join(c.dir, "up.lock"))
	if err != nil {
		return nil, err
	}
	return func() { lock.Close() }, nil
}

// start is bonito up, whose answer the caller puts in its own words.
func (c *cloudHere) start(ctx context.Context) (upResult, error) {
	c.free()
	var out bytes.Buffer
	var made upResult
	quiet := c.env
	quiet.Stdout = &out
	if err := up(ctx, quiet, []string{"--data", c.dir, "--json"}); err != nil {
		return made, err
	}
	return made, json.Unmarshal(out.Bytes(), &made)
}

// upgrade starts the server once with this version of Bonito, for data that an
// earlier one used last.
func (c *cloudHere) upgrade(ctx context.Context) error {
	release, err := c.stop(ctx)
	if err != nil {
		return err
	}
	release()
	was := c.was
	if _, err := c.start(ctx); err != nil {
		return err
	}
	if err := c.take(); err != nil || was {
		return err
	}
	if release, err = c.stop(ctx); err == nil {
		release()
	}
	c.was = false
	return err
}

// back starts the server again after something did not work, if it ran before.
func (c *cloudHere) back(ctx context.Context) {
	if !c.was {
		return
	}
	if _, err := c.start(context.WithoutCancel(ctx)); err != nil {
		fmt.Fprintf(c.env.Stderr, "The server did not start again: %s\n", clean(message(err)))
	}
}

type localData struct{ there, fresh bool }

// look says what is on this computer, and refuses data that cannot be shared.
func (c *cloudHere) look(ctx context.Context) (localData, error) {
	var d localData
	if _, follows := store.Follows(c.dir); follows {
		return d, errors.New("This computer keeps a copy of another server, so it has no drives of its own to connect. Use another computer, or another folder with --data.")
	}
	if _, err := os.Stat(filepath.Join(c.dir, "bonito.db")); errors.Is(err, fs.ErrNotExist) {
		return d, nil
	} else if err != nil {
		return d, err
	}
	s, err := store.Attach(c.dir, store.Options{Getenv: c.env.Getenv}) // of a bucket, if it has one
	if err != nil {
		return d, err
	}
	defer s.Close()
	d.there = true
	d.fresh, err = s.Fresh(ctx)
	return d, err
}

type cloudResult struct {
	Connected bool     `json:"connected"`
	Address   string   `json:"address,omitempty"`
	Brought   string   `json:"brought,omitempty"` // "up" or "down", or empty when nothing moved
	Aside     string   `json:"aside,omitempty"`   // where the earlier drives of this computer are
	Missing   []string `json:"missing,omitempty"`
	Data      string   `json:"data"`
	Drive     string   `json:"drive,omitempty"`
	Folder    string   `json:"folder,omitempty"`
	NoFolder  string   `json:"folder_problem,omitempty"`
	OldCopies int64    `json:"old_copies,omitempty"` // bytes of large files from before, which the limit of this computer leaves alone
	Freed     int64    `json:"freed,omitempty"`      // bytes of them that --free-space removed
}

func cloudConnect(ctx context.Context, env Env, args []string) error {
	fs := flags("cloud connect")
	data := fs.String("data", "", dataHelp)
	fromInput := fs.Bool("key-stdin", false, "read the key from the input, for scripts; for S3 the key ID comes first, on a line of its own")
	aside := fs.Bool("set-aside", false, "use the drives in the project, and put the ones on this computer aside")
	freeSpace := fs.Bool("free-space", false, "once the project has everything, remove the old copies of large files from this computer without asking")
	asJSON := fs.Bool("json", false, "print JSON")
	rest, ok, err := parse(env, fs, args, "cloud connect [PROJECT-URL | s3://BUCKET?region=REGION&endpoint=URL]", -1)
	if !ok {
		if err == nil {
			fmt.Fprintf(env.Stdout, "Bonito asks for the secret key and does not show it. Scripts can set %s and %s,\nor for S3 AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY.\n", cloudURLVar, cloudKeyVar)
		}
		return err
	}
	if len(rest) > 1 {
		return Usagef("give only the project URL. Bonito asks for the key, so that your shell does not save it. If you typed it here, make a new one in the project")
	}
	c, err := openCloudHere(env, *data)
	if err != nil {
		return err
	}
	defer c.free()
	place, err := cloud.Of(c.dir)
	if err != nil {
		return err
	}
	before := ""
	var local localData
	if place != nil {
		before = place.Address
	}
	if place == nil || place.Step != cloud.Connected {
		local, err = c.look(ctx)
		if errors.Is(err, store.ErrOtherVersion) {
			if err = c.upgrade(ctx); err == nil {
				local, err = c.look(ctx)
			}
		}
		if err != nil {
			return err
		}
	}
	set, err := askSettings(ctx, env, strings.Join(rest, ""), before, *fromInput)
	if err != nil {
		return err
	}
	link := cloud.NewLink(c.dir, "", set, quietLog)
	link.Patient = true
	defer link.Close()
	id, empty, err := link.Look(ctx)
	if err != nil {
		return notConnected(ctx, link, err)
	}

	if empty && place == nil && (!local.there || local.fresh) && !*fromInput && isTerminal(env.Stdin) {
		// Drives that begin here would later be other ones than those with the files.
		if _, err := agreed(ctx, env, false, "The project is empty, and this computer has no files yet. If your files are on another computer, connect that one first.\nGo on with this one?"); err != nil {
			return err
		}
	}

	bucket := "" // that this server had of its own
	if place == nil || place.Step != cloud.Connected {
		if bucket, err = store.BucketOf(ctx, c.dir); err != nil {
			return err
		}
	}
	replaced := false
	result := cloudResult{Connected: true, Address: set.Address, Data: c.dir}
	switch {
	case place != nil && place.ID != id && place.Step == cloud.Connected:
		return fmt.Errorf("This computer is connected to %s already, and what is at %s now is something else. Nothing was changed. To leave the first one: bonito cloud disconnect", clean(cloud.Name(place.Address)), clean(cloud.Name(set.Address)))
	case place != nil && place.ID != id:
		return fmt.Errorf("Connecting this computer to %s was interrupted. Finish that first with bonito cloud connect %s, or give it up with bonito cloud disconnect.", clean(cloud.Name(place.Address)), quote(place.Address))
	case place != nil && place.Step == cloud.Connected:
		old, _ := cloud.Load(c.home, c.dir)
		replaced = old.Key != set.Key
		err = c.newKey(ctx, *place, set)
	case place != nil || empty:
		result.Brought = "up"
		err = c.putUp(ctx, link, id, set, local)
	default:
		result.Brought = "down"
		result.Aside, err = c.bringDown(ctx, link, id, set, local, *aside)
	}
	if both := (*twoSets)(nil); errors.As(err, &both) {
		// Returned errors lose line breaks. Keep each command on its own line.
		fmt.Fprintf(env.Stderr, "bonito cloud connect: %s\n", cleanLines(both.text))
		return Exit(1, nil)
	} else if err != nil {
		return err
	}
	link.Close()
	made, err := c.start(ctx)
	if err != nil {
		return fmt.Errorf("This computer is connected, but its server did not start: %w", err)
	}
	result.Drive, result.Folder, result.NoFolder = made.Drive, made.Folder, made.NoFolder
	space, notFreed := spaceOf(ctx, c.dir, made.URL, 0)
	if notFreed == nil && *freeSpace && space.Earlier > 0 {
		before := space.Earlier
		var after store.Space
		if after, notFreed = spaceOf(ctx, c.dir, made.URL, space.Most); notFreed == nil {
			space, result.Freed = after, before-after.Earlier
		}
	}
	if result.OldCopies = space.Earlier; !*freeSpace {
		notFreed = nil
	} else if notFreed != nil {
		notFreed = fmt.Errorf("This computer is connected, but the old copies of large files were not removed from it. Try again with bonito cloud space --keep 5. (%s)", clean(message(notFreed)))
	}
	if *asJSON {
		return errors.Join(printJSON(env.Stdout, result), notFreed)
	}
	name := clean(cloud.Name(set.Address))
	switch result.Brought {
	case "up":
		fmt.Fprintf(env.Stdout, "Your drives are in %s now, and stay on this computer too.\n", name)
	case "down":
		fmt.Fprintf(env.Stdout, "The drives in %s are on this computer now.\n", name)
	default:
		fmt.Fprintf(env.Stdout, "This computer is connected to %s. The key you entered is saved.\n", name)
		if replaced {
			fmt.Fprintln(env.Stdout, otherSignIns)
		}
	}
	fmt.Fprintf(env.Stdout, "Drive: %s\n", clean(result.Drive))
	if result.Folder != "" {
		fmt.Fprintf(env.Stdout, "Folder: %s\n", clean(result.Folder))
	}
	if result.NoFolder != "" {
		fmt.Fprintf(env.Stdout, "No folder: %s\n", result.NoFolder)
	}
	if result.Aside != "" {
		fmt.Fprintf(env.Stdout, "The earlier drives of this computer were put aside in %s\nThey take up space there. Delete that folder when you do not need them any more.\n", clean(result.Aside))
	}
	switch {
	case bucket == "":
	case result.Aside != "":
		fmt.Fprintf(env.Stdout, "Their large files stay in their own bucket, %s. Keep what is in it as long as you keep that folder.\n", clean(bucket))
	case sameBucket(bucket, set):
		fmt.Fprintf(env.Stdout, "Do not delete the bucket %s: it now holds your shared drives.\nWhat Bonito put there before is still in it and takes up space. Those are the objects%s called bonito.txt or with a name of 64 letters and digits.\n", clean(bucket), inFolderOf(bucket))
	case result.Brought == "up":
		fmt.Fprintf(env.Stdout, "Bonito does not use your earlier bucket any more: %s\nWhat it put there takes up space until you delete it. First check that bonito cloud status shows no problem.\n", clean(bucket))
	}
	switch result.Brought {
	case "up":
		fmt.Fprintf(env.Stdout, "\nOn each of your other computers, install Bonito and run this. It asks for the same secret key:\n\n  bonito cloud connect %s\n\n%s\n", quote(set.Address), keepKey)
	case "down":
		fmt.Fprintln(env.Stdout, "\nLarge files stay in the project until you open them here.\nTo see the other drives as folders too: bonito mount DRIVE\nTo let an agent on this computer use them: bonito connect")
	}
	if result.Freed > 0 {
		fmt.Fprintf(env.Stdout, "\nThe old copies of your large files are gone from this computer, which freed %s.\n", readable(result.Freed))
	}
	if notFreed != nil {
		return notFreed
	}
	if space.Earlier > 0 {
		offerSpace(ctx, env, c.dir, made.URL, name, space, !*freeSpace && !*fromInput && isTerminal(env.Stdin))
	}
	offerLogin(ctx, env, unsetLoginFlags(), false)
	return nil
}

// sameBucket reports whether a server's own bucket may be the one that the
// settings of shared storage lead to. If in doubt it says yes.
func sameBucket(own string, shared cloud.Settings) bool {
	a, err := url.Parse(own)
	b, err2 := url.Parse(shared.Address)
	if err != nil || err2 != nil {
		return true
	}
	host := func(address string) string {
		e, err := url.Parse(address)
		if err != nil || strings.HasSuffix(e.Hostname(), ".amazonaws.com") {
			return "" // as without an endpoint
		}
		return strings.ToLower(strings.Replace(e.Host, ".storage.supabase.", ".supabase.", 1))
	}
	at := host(a.Query().Get("endpoint"))
	if shared.S3() {
		return a.Host == b.Host && at == host(b.Query().Get("endpoint"))
	}
	return a.Host == remote.SupabaseBucket && at == host(shared.Address)
}

func inFolderOf(bucket string) string {
	if u, err := url.Parse(bucket); err == nil && strings.Trim(u.Path, "/") != "" {
		return " in the folder " + clean(strings.Trim(u.Path, "/"))
	}
	return ""
}

var quietLog = slog.New(slog.DiscardHandler)

// notConnected puts why the storage could not be opened in words for the one
// who just typed its address and key.
func notConnected(ctx context.Context, link *cloud.Link, err error) error {
	if ctx.Err() != nil {
		return errStoppedAsking
	}
	state := link.State()
	name := clean(cloud.Name(state.Address))
	switch state.Problem {
	case cloud.BadKey:
		return fmt.Errorf("%s does not take that key. Nothing was changed. Check that the URL and the secret key are of the same project, and that the key was not deleted.", name)
	case cloud.Offline:
		return fmt.Errorf("Cannot reach %s. Nothing was changed. Check the address and the internet connection. Supabase pauses a free project that nobody used for a while: open it in the dashboard to wake it.", name)
	case cloud.Newer:
		return fmt.Errorf("A newer Bonito uses %s. Nothing was changed. Update Bonito on this computer first.", name)
	}
	return fmt.Errorf("%s Nothing was changed on this computer.", strings.TrimSuffix(clean(message(err)), cloud.StillWorks))
}

// newKey is for a computer that is connected already.
func (c *cloudHere) newKey(ctx context.Context, place cloud.Place, set cloud.Settings) error {
	release, err := c.stop(ctx)
	if err != nil {
		return err
	}
	defer release()
	place.Address = set.Address
	return errors.Join(cloud.Save(c.home, c.dir, set), place.Save(c.dir))
}

// fill runs until the folder and the storage are the same, and says how far it is.
func (c *cloudHere) fill(ctx context.Context, link *cloud.Link, dir, doing string, count func() int64) error {
	defer context.AfterFunc(ctx, link.Close)()
	live := newLive(c.env.Stderr)
	defer live.stop()
	wait := time.AfterFunc(progressAfter, func() {
		live.show(func() string { return fmt.Sprintf("%s: %s so far", doing, readable(count())) })
	})
	defer wait.Stop()
	return cloud.Fill(dir, store.Options{Shared: link, Version: Version, Log: quietLog, Getenv: c.env.Getenv})
}

// putUp makes the drives of this computer the ones in the empty storage.
func (c *cloudHere) putUp(ctx context.Context, link *cloud.Link, id string, set cloud.Settings, local localData) error {
	if !local.there {
		// The first start makes the owner and a drive, as it does everywhere.
		if _, err := c.start(ctx); err != nil {
			return err
		}
		if err := c.take(); err != nil {
			return err
		}
	}
	release, err := c.stop(ctx)
	if err != nil {
		return err
	}
	defer func() { release() }()
	place := cloud.Place{ID: id, Address: set.Address, Step: cloud.Sending}
	err = errors.Join(server.KeepPlace(ctx, c.dir), cloud.Save(c.home, c.dir, set))
	if err == nil {
		err = place.Save(c.dir)
	}
	if err == nil {
		err = c.fill(ctx, link, c.dir, "Putting your drives up", link.SentBytes.Load)
	}
	if err == nil {
		place.Step = cloud.Connected
		return place.Save(c.dir)
	}

	why := clean(message(err))
	if ctx.Err() != nil {
		why = "Stopped."
	}
	soon, cancel := context.WithTimeout(context.WithoutCancel(ctx), giveUpWait)
	defer cancel()
	still, settled := c.settleSending(soon, id, set, quietLog)
	if settled != nil {
		return fmt.Errorf("%s Your files are safe on this computer, but it cannot be checked now how much arrived in %s, so the drive stays stopped. When you are online, run bonito cloud connect again to go on, or bonito cloud disconnect to give it up.", why, clean(cloud.Name(set.Address)))
	}
	release()
	release = func() {}
	c.back(ctx)
	if still {
		return fmt.Errorf("%s Your files are safe on this computer. Run bonito cloud connect again to finish.", why)
	}
	return fmt.Errorf("%s Your drives are only on this computer, as before. Run bonito cloud connect again to go on where it stopped.", why)
}

// settleSending finds out whether drives that were on their way up count as
// arrived. If not, the folder is an ordinary one again.
func (c *cloudHere) settleSending(ctx context.Context, id string, set cloud.Settings, log *slog.Logger) (arrived bool, err error) {
	link := cloud.NewLink("", id, set, log)
	defer link.Close()
	_, empty, err := link.Look(ctx)
	if err != nil {
		return false, err
	}
	if !empty {
		return true, nil
	}
	return false, errors.Join(cloud.Remove(c.dir), cloud.Forget(c.home, c.dir))
}

// bringDown fetches the drives in the storage beside the ones here, and then
// exchanges them. Until that nothing here is touched, and the server goes on.
func (c *cloudHere) bringDown(ctx context.Context, link *cloud.Link, id string, set cloud.Settings, local localData, setAside bool) (aside string, err error) {
	run, _ := readRun(c.dir)
	name := clean(cloud.Name(set.Address))
	both := c.twoSets(name, set.Address)
	if local.there && !local.fresh && !setAside {
		return "", both
	}
	if err := c.nothingUnsent(ctx, run.URL); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(id))
	stage := filepath.Join(c.dir, "connecting-"+hex.EncodeToString(sum[:6]))
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return "", err
	}
	if err := c.fill(ctx, link, stage, "Bringing your drives here", link.GotBytes.Load); err != nil {
		why := clean(message(err))
		if ctx.Err() != nil {
			why = "Stopped."
		}
		return "", fmt.Errorf("%s Nothing was changed on this computer. Run bonito cloud connect again to go on where it stopped.", why)
	}

	mounts, err := c.unmountAll(ctx, run.URL)
	if err != nil {
		return "", err
	}
	release, err := c.stop(ctx)
	if err != nil {
		return "", err
	}
	defer func() {
		release()
		if err != nil {
			c.back(ctx)
		}
	}()
	// Someone may have saved something since.
	if local, err = c.look(ctx); err != nil {
		return "", err
	} else if local.there && !local.fresh && !setAside {
		return "", both
	}
	if local.there {
		if err := server.KeepPlace(ctx, c.dir); err != nil {
			return "", err
		}
	}
	keep := local.there && !local.fresh
	if !keep {
		if err := store.KeepClaim(ctx, c.dir, stage); err != nil {
			return "", err
		}
	}
	old := filepath.Join(c.dir, "before-cloud-"+time.Now().Format("20060102-150405"))
	// The next up signs this computer in to the drives that came. Its earlier
	// sign-in is of data that is not used any more.
	if err := errors.Join(cloud.Save(c.home, c.dir, set), os.WriteFile(filepath.Join(c.dir, signInFile), nil, 0o600), c.forgetServer(run.URL)); err != nil {
		return "", err
	}
	place := cloud.Place{ID: id, Address: set.Address, From: stage, Aside: old, KeepOld: keep}
	if err := place.Exchange(c.dir); err != nil {
		return "", fmt.Errorf("The drives are here but could not be put in place: %w. Run bonito cloud connect again.", err)
	}
	for _, r := range mounts { // the drives that came can have the folders of those that left
		if there, err := store.HasDrive(ctx, c.dir, r.DriveID); err == nil && !there {
			_ = os.Remove(filepath.Join(r.state, mountFile))
		}
	}
	if keep {
		aside = old
	}
	return aside, nil
}

// twoSets says what to do when both sides have files.
type twoSets struct{ text string }

func (t *twoSets) Error() string { return t.text }

func (c *cloudHere) twoSets(name, address string) error {
	program := self(c.env)
	return &twoSets{fmt.Sprintf(`This computer and %s both have files, and they are not the same drives. Nothing was changed. You can:

  Use the drives in the project, and put the ones on this computer aside in a folder:
    %[2]s cloud connect --set-aside %[3]s
  To have the files of this computer in the project too, run this before it:
    %[2]s export ~/bonito-copy Drive
  and this after it:
    %[2]s import ~/bonito-copy Drive:from-this-computer

  Or keep the drives of this computer, and connect it to another, empty project.`, name, program, quote(address))}
}

// serversAt are the saved sign-ins to the server that was at an address.
func (c *cloudHere) serversAt(url string) []string {
	cfg, err := config.Load(c.env.Getenv)
	if err != nil || url == "" {
		return nil
	}
	var names []string
	for _, s := range cfg.Servers {
		if s.URL == url {
			names = append(names, s.Name)
		}
	}
	return names
}

func (c *cloudHere) nothingUnsent(ctx context.Context, url string) error {
	cfg, err := config.Load(c.env.Getenv)
	if err != nil {
		return err
	}
	names := c.serversAt(url)
	for _, m := range lookAtMounts(ctx, cfg, "") {
		if !slices.Contains(names, m.Server) {
			continue
		}
		if n := max(m.Status.Unsent, len(m.Unsent)); n > 0 {
			return fmt.Errorf("%s has %s that the drive does not have yet. Nothing was changed. See bonito status, and try again when everything is saved.", clean(m.Folder), counted(n, "change"))
		}
		if m.Status.Local > 0 {
			fmt.Fprintf(c.env.Stderr, "%s holds files that are only in that folder: %s. They stay on this computer, in %s, but the folder will show the other drive.\n", clean(m.Folder), listed(m.Status.Local, m.Status.LocalPaths), clean(filepath.Join(c.home, mountsFolder)))
		}
	}
	return nil
}

func (c *cloudHere) unmountAll(ctx context.Context, url string) (all []mountRecord, err error) {
	names := c.serversAt(url)
	for _, r := range everyMount(c.home) {
		if !slices.Contains(names, r.Server) {
			continue
		}
		if r.Address != "" {
			left, err := stopMount(ctx, r, false)
			if err != nil {
				return nil, fmt.Errorf("%w Nothing else was changed. Close what uses the folder, then run bonito cloud connect again.", err)
			}
			if left.Left > 0 {
				return nil, fmt.Errorf("Not saved to the drive yet from %s: %s. Run %s, wait until bonito status says that everything is saved, then run bonito cloud connect again.", clean(r.Folder), unsentWords(left.Left, left.Unsent), r.command())
			}
		}
		unkeepMount(r.state)
		all = append(all, r)
	}
	return all, nil
}

func (c *cloudHere) forgetServer(url string) error {
	names := c.serversAt(url)
	if len(names) == 0 {
		return nil
	}
	return config.Update(c.env.Getenv, func(cfg *config.Config) error {
		cfg.Servers = slices.DeleteFunc(cfg.Servers, func(s config.Server) bool { return slices.Contains(names, s.Name) })
		if on, _, _ := strings.Cut(cfg.Default, "/"); slices.Contains(names, on) {
			cfg.Default = ""
		}
		return nil
	})
}

func cloudDisconnect(ctx context.Context, env Env, args []string) error {
	fs := flags("cloud disconnect")
	data := fs.String("data", "", dataHelp)
	without := fs.Bool("without-missing", false, "go on without the large files that are only in the project, and list them first")
	yes := fs.Bool("yes", false, "with --without-missing, do not ask")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, ok, err := parse(env, fs, args, "cloud disconnect [options]", 0); !ok {
		return err
	}
	c, err := openCloudHere(env, *data)
	if err != nil {
		return err
	}
	defer c.free()
	place, err := cloud.Of(c.dir)
	if err != nil {
		return err
	}
	if place == nil {
		if err := cloud.Forget(c.home, c.dir); err != nil {
			return err
		}
		if *asJSON {
			return printJSON(env.Stdout, cloudResult{Data: c.dir})
		}
		fmt.Fprintln(env.Stdout, "This computer is not connected to a project.")
		return nil
	}
	result := cloudResult{Address: place.Address, Data: c.dir}
	release, err := c.stop(ctx)
	if err != nil {
		return err
	}
	if place.Step == cloud.Connected {
		result.Missing, err = c.leave(ctx, *place, *without, *yes)
	} else {
		err = cloud.Remove(c.dir)
	}
	release()
	if err != nil {
		c.back(ctx)
		return err
	}
	if err := cloud.Forget(c.home, c.dir); err != nil {
		return err
	}
	if _, err := c.start(ctx); err != nil {
		return fmt.Errorf("This computer is on its own now, but its server did not start: %w", err)
	}
	if *asJSON {
		return printJSON(env.Stdout, result)
	}
	have := "Everything that was on it"
	if len(result.Missing) > 0 {
		have = "Everything but the files listed above"
	}
	fmt.Fprintf(env.Stdout, "Disconnected. %s is an ordinary drive of this computer now, and changes stay here.\nThe drives in %s are as they were, and your other computers go on with them. The key is no longer saved on this computer.\n",
		have, clean(cloud.Name(place.Address)))
	return nil
}

// leave makes a whole copy of the data that shares nothing, and puts it in the
// place of the shared one.
func (c *cloudHere) leave(ctx context.Context, place cloud.Place, without, yes bool) (missing []string, err error) {
	set, err := cloud.Load(c.home, c.dir)
	if errors.Is(err, fs.ErrNotExist) {
		set, err = cloud.Settings{Address: place.Address}, nil
	}
	if err != nil {
		return nil, err
	}
	// A copy is not made inside the folder that it is of.
	stage := c.dir + ".leaving"
	if without {
		missing, err = c.copyWithout(ctx, stage)
		if err == nil && len(missing) > 0 {
			fmt.Fprintf(c.env.Stderr, "The content of these is only in %s and will be missing here:\n", clean(cloud.Name(place.Address)))
			for _, m := range missing {
				fmt.Fprintf(c.env.Stderr, "  %s\n", clean(m))
			}
			_, err = agreed(ctx, c.env, yes, "Go on without them?")
		}
	} else {
		err = c.copyWhole(ctx, place, set, stage)
	}
	if err == nil {
		err = cloud.Movable(stage, c.dir)
	}
	if err != nil {
		return missing, err
	}
	if err := store.KeepClaim(ctx, c.dir, stage); err != nil {
		return missing, err
	}
	place.From, place.Aside, place.Leaving = stage, filepath.Join(c.dir, "leaving-old"), true
	return missing, place.Exchange(c.dir)
}

func (c *cloudHere) copyWhole(ctx context.Context, place cloud.Place, set cloud.Settings, stage string) error {
	link := cloud.NewLink(c.dir, place.ID, set, quietLog)
	link.Patient = true
	defer link.Close()
	defer context.AfterFunc(ctx, link.Close)()
	live := newLive(c.env.Stderr)
	defer live.stop()
	wait := time.AfterFunc(progressAfter, func() {
		live.show(func() string {
			return fmt.Sprintf("Bringing large files here: %s so far", readable(link.GotBytes.Load()))
		})
	})
	defer wait.Stop()
	s, err := store.Open(c.dir, store.Options{Shared: link, Version: Version, Log: quietLog})
	if err != nil {
		return err
	}
	_, err = s.Backup(ctx, stage, false)
	err = errors.Join(err, s.Close())
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return errors.New("Stopped. This computer is still connected. Run bonito cloud disconnect again to go on where it stopped.")
	case link.State().Problem != "":
		return fmt.Errorf("Some large files are only in %s and cannot be fetched now. This computer is still connected and nothing was changed. Try again when it is online, or see what would be missing: bonito cloud disconnect --without-missing", clean(cloud.Name(place.Address)))
	}
	return fmt.Errorf("This computer is still connected and nothing was changed: %w", err)
}

// copyWithout copies what is on this computer and says what is not.
func (c *cloudHere) copyWithout(ctx context.Context, stage string) ([]string, error) {
	if err := os.RemoveAll(stage); err != nil {
		return nil, err
	}
	if _, err := store.Restore(ctx, c.dir, stage, store.RestoreOptions{Options: store.Options{Log: quietLog}, Damaged: true, Apart: true}); err != nil {
		return nil, err
	}
	return store.Missing(ctx, stage)
}

// openCloud is the link of the server that starts on a folder, or nil for an
// ordinary one. opened is called once the store is open.
func openCloud(ctx context.Context, env Env, dir string, log *slog.Logger) (link *cloud.Link, opened func() error, err error) {
	nothing := func() error { return nil }
	if place, err := cloud.Of(dir); err != nil || place == nil {
		return nil, nothing, err
	}
	home, err := configDir(env)
	if err != nil {
		return nil, nothing, err
	}
	c := &cloudHere{env: env, home: home, dir: dir}
	if err := c.take(); err != nil {
		return nil, nothing, err
	}
	defer c.free()
	if err := cloud.Finish(dir); err != nil {
		return nil, nothing, err
	}
	place, err := cloud.Of(dir)
	if err != nil || place == nil {
		return nil, nothing, errors.Join(err, cloud.Forget(home, dir))
	}
	set, err := cloud.Load(home, dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Warn("the saved key cannot be read", "error", err)
	}
	set.Address = cmp.Or(set.Address, place.Address)
	if place.Step == cloud.Sending {
		arrived, err := c.settleSending(ctx, place.ID, set, log)
		if err != nil {
			return nil, nothing, fmt.Errorf("Connecting this computer to %s was interrupted, and it cannot be checked now how far it came. When you are online, run bonito cloud connect to go on, or bonito cloud disconnect to give it up. Your files are safe. (%s)", clean(cloud.Name(place.Address)), clean(message(err)))
		}
		if !arrived {
			fmt.Fprintf(env.Stderr, "Connecting to %s was interrupted, so the drives are only on this computer. Run bonito cloud connect again.\n", clean(cloud.Name(place.Address)))
			return nil, nothing, nil
		}
		opened = func() error { return cloud.Place{ID: place.ID, Address: place.Address}.Save(dir) }
	}
	if opened == nil {
		opened = nothing
	}
	return cloud.NewLink(dir, place.ID, set, log), opened, nil
}

type cloudReport struct {
	Connected  bool   `json:"connected"`
	Address    string `json:"address,omitempty"`
	Running    bool   `json:"running"`
	Unfinished bool   `json:"unfinished,omitempty"` // connecting was interrupted
	Problem    string `json:"problem,omitempty"`    // offline, key, newer or storage
	Message    string `json:"message,omitempty"`

	OfflineSince time.Time `json:"offline_since,omitzero"`
	ProblemSince time.Time `json:"problem_since,omitzero"`
	LastReceived time.Time `json:"last_received,omitzero"`
	LastSent     time.Time `json:"last_sent,omitzero"`
	Waiting      int       `json:"waiting"` // changes in folders of this computer

	Upgrade bool `json:"upgrade,omitempty"` // files can only be read until an update of Bonito is finished
	Late    bool `json:"late,omitempty"`    // the project has not answered just now, so there may be more news
}

func cloudStatus(ctx context.Context, env Env, args []string) error {
	fs := flags("cloud status")
	data := fs.String("data", "", dataHelp)
	asJSON := fs.Bool("json", false, "print JSON")
	if _, ok, err := parse(env, fs, args, "cloud status [options]", 0); !ok {
		return err
	}
	if err := noAgent(env); err != nil {
		return err
	}
	dir, err := dataFolder(env, *data)
	if err != nil {
		return err
	}
	place, err := cloud.Of(dir)
	if err != nil {
		return err
	}
	w := env.Stdout
	if place == nil {
		if *asJSON {
			return printJSON(w, cloudReport{})
		}
		fmt.Fprintln(w, "Not connected. The drives of this computer are only on it. To use them on your other computers too: bonito cloud connect")
		return nil
	}
	report := cloudReport{Address: place.Address, Connected: place.Step != cloud.Sending, Unfinished: place.Step != cloud.Connected}
	run, on := running(ctx, dir)
	state := cloud.LastState(dir)
	if on {
		var s server.State
		asking, cancel := context.WithTimeout(ctx, statusWait)
		err := here{dir, run.URL, true}.ask(asking, "state?look", nil, &s)
		cancel()
		if err == nil && s.Cloud != nil {
			state, report.Running = *s.Cloud, true
		}
	}
	report.Problem, report.Message, report.LastReceived, report.LastSent = state.Problem, state.Message, state.Received, state.Sent
	report.Upgrade, report.Late = state.Upgrade, state.Late
	if report.ProblemSince = state.Since; state.Problem == cloud.Offline {
		report.OfflineSince = state.Since
	}
	cfg, err := config.Load(env.Getenv)
	if err != nil {
		return err
	}
	names := (&cloudHere{env: env}).serversAt(run.URL)
	here := map[string]bool{}
	for _, s := range cfg.Servers {
		here[s.Name] = onThisComputer(s.URL)
	}
	for _, m := range lookAtMounts(ctx, cfg, "") {
		// A server that is stopped does not say which sign-in is the one to it.
		if slices.Contains(names, m.Server) || !on && here[m.Server] {
			report.Waiting += max(m.Status.Unsent, len(m.Unsent))
		}
	}
	if *asJSON {
		return printJSON(w, report)
	}
	name := clean(cloud.Name(place.Address))
	switch {
	case report.Unfinished:
		fmt.Fprintf(w, "Connecting to %s was interrupted. Run bonito cloud connect again.\n", name)
		return nil
	case !report.Running:
		fmt.Fprintf(w, "Connected to %s, but Bonito is not running on this computer, so nothing is sent or received. Start it with bonito up.\n", name)
	case report.Problem != "":
		fmt.Fprintf(w, "%s\nSince: %s\n", clean(report.Message), age(report.ProblemSince))
	case report.Late:
		fmt.Fprintf(w, "Connected to %s, which has not answered yet. Ask again in a moment to see the latest.\n", name)
	default:
		fmt.Fprintf(w, "Connected to %s.\n", name)
	}
	if report.Upgrade {
		fmt.Fprintln(w, upgradeWaits)
	}
	fmt.Fprintf(w, "Last change received: %s\nLast change sent: %s\n", whenOrNever(report.LastReceived), whenOrNever(report.LastSent))
	if report.Waiting > 0 {
		fmt.Fprintf(w, "Waiting on this computer: %s. bonito status lists them.\n", counted(report.Waiting, "change"))
	} else {
		fmt.Fprintln(w, "Nothing waits on this computer.")
	}
	return nil
}

func whenOrNever(t time.Time) string {
	if t.IsZero() {
		return "none yet"
	}
	return age(t)
}

// printCloud is the line about the storage that up and status share.
func printCloud(w io.Writer, s *cloud.State) {
	if s == nil {
		return
	}
	switch {
	case s.Problem != "":
		fmt.Fprintf(w, "Cloud: %s (since %s)\n", clean(s.Message), age(s.Since))
	default:
		fmt.Fprintf(w, "Cloud: connected to %s\n", clean(cloud.Name(s.Address)))
	}
	if s.Upgrade {
		fmt.Fprintln(w, upgradeWaits)
	}
}

const upgradeWaits = "The update of Bonito on this computer is not finished. Until the project answers, you can read your files but not change them."

// sharesHere reports whether the server at an address is the one of this
// computer and shares its drives with others.
func sharesHere(env Env, url string) bool {
	home, err := configDir(env)
	if err != nil {
		return false
	}
	for _, dir := range []string{filepath.Join(home, "server"), readAutostart(home).Server} {
		if run, err := readRun(dir); dir != "" && err == nil && run.URL == url {
			place, err := cloud.Of(dir)
			return err == nil && place != nil
		}
	}
	return false
}

// sayLate says how long access that was ended can go on where drives are shared.
func sayLate(env Env, server api.Server) {
	if server.Shared {
		fmt.Fprintln(env.Stdout, "Your other computers stop it once they hear of this. That takes up to a minute on one that is online. One that is offline goes on showing the files it has until it is online again.")
	}
}

// tellNotice passes on what a server says that everyone should know now.
func tellNotice(ctx context.Context, env Env, name string) {
	c, err := config.Load(env.Getenv)
	if err != nil {
		return
	}
	for _, s := range c.Servers {
		if s.Name != name {
			continue
		}
		if !sharesHere(env, s.URL) {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, statusWait)
		defer cancel()
		if me, err := dial(s, session(env)).Me(ctx); err == nil && me.Server.Notice != "" {
			fmt.Fprintf(env.Stdout, "Note: %s\n", clean(me.Server.Notice))
		}
		return
	}
}
