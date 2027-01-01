package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/server"
	"github.com/bonito-labs/drive/internal/store"
)

func init() {
	register(Command{Name: "follow", Summary: "Keep a copy of another server here, ready to take over", Run: follow})
	register(Command{Name: "follow add", Summary: "Let another computer keep a copy of this server", Run: followAdd})
	register(Command{Name: "follow list", Summary: "List the computers that keep a copy", Run: followList})
	register(Command{Name: "follow remove", Summary: "Stop sending a copy to one of them", Run: followRemove})
	register(Command{Name: "move", Summary: "Move this server to another computer", Run: move})
	register(Command{Name: "use", Summary: "Point this computer's sign-in at a new address of its server", Run: use})
}

// here is the server of a data folder of this computer, running or not.
type here struct {
	dir     string
	url     string
	running bool
}

func serverAt(ctx context.Context, env Env, data string) (here, error) {
	dir, err := dataFolder(env, data)
	if err != nil {
		return here{}, err
	}
	run, ok := running(ctx, dir)
	return here{dir, run.URL, ok}, nil
}

func (h here) ask(ctx context.Context, what string, in, out any) error {
	return server.Local(ctx, h.dir, h.url, what, in, out, nil)
}

func (h here) state(ctx context.Context) (server.State, error) {
	var state server.State
	if !h.running {
		return state, errors.New("The server here is not running. Start it with bonito up.")
	}
	return state, h.ask(ctx, "state", nil, &state)
}

// leading is the server here, which has to be running and in charge.
func leading(ctx context.Context, env Env, data string) (here, server.State, error) {
	h, err := serverAt(ctx, env, data)
	if err != nil {
		return h, server.State{}, err
	}
	state, err := h.state(ctx)
	if err == nil && state.Role != server.Leader {
		err = errors.New("The server here does not lead. See bonito status.")
	}
	return h, state, err
}

const dataHelp = "`FOLDER` of the server (default: the Bonito folder of this computer)"

// pasted is a line to paste into a shell, with a link that a server made.
func pasted(command, link, kind string) (string, error) {
	if l, err := client.ParseLink(link); err != nil || l.Kind != kind || strings.ContainsFunc(link, func(r rune) bool {
		return unsafeRune(r) || unicode.IsSpace(r) || strings.ContainsRune("'\"`\\$", r)
	}) {
		return "", errors.New("The server made a link that cannot be trusted.")
	}
	return "bonito " + command + " '" + link + "'", nil
}

func followAdd(ctx context.Context, env Env, args []string) error {
	fs := flags("follow add")
	data := fs.String("data", "", dataHelp)
	yes := fs.Bool("yes", false, "do not ask")
	if _, ok, err := parse(env, fs, args, "follow add [options]", 0); !ok {
		return err
	}
	h, state, err := leading(ctx, env, *data)
	if err != nil {
		return err
	}
	if state.RelayPending {
		return errors.New(pendingRelay + " Run bonito reach and try again when the relay reconnects.")
	}
	if state.Relay && !state.RelayConnected {
		return errors.New("Relay sharing is off. Run bonito share on before adding a computer.")
	}
	fmt.Fprintln(env.Stderr, "A copy holds everything on this server: all drives with their history, all people and the hashes of all tokens.\nGive the line only to a computer that may have all of it.")
	if ok, err := agreed(ctx, env, *yes, "Make the line?"); !ok {
		return err
	}
	share := !state.Relay && onThisComputer(state.URL) && isTerminal(env.Stdin) && !*yes
	if share {
		if share, err = ask(ctx, env, "Only this computer can reach this server now. Let other computers on this network reach it?"); err != nil {
			return err
		}
	}
	var line server.FollowLine
	if err := h.ask(ctx, "follow/add", map[string]any{"share": share}, &line); err != nil {
		return err
	}
	command, err := pasted("follow", line.Link, "follow")
	if err != nil {
		return err
	}
	fmt.Fprintf(env.Stderr, "Run this on the computer that keeps the copy. It works once, for %s.\n", span(time.Until(line.Expires)+time.Minute))
	if !state.Relay && onThisComputer(line.Link) {
		fmt.Fprintln(env.Stderr, "This line only works on this computer. To reach the server from another one: bonito share on.")
	}
	fmt.Fprintln(env.Stdout, command)
	return nil
}

func followList(ctx context.Context, env Env, args []string) error {
	fs := flags("follow list")
	data := fs.String("data", "", dataHelp)
	asJSON := fs.Bool("json", false, "print JSON")
	if _, ok, err := parse(env, fs, args, "follow list [options]", 0); !ok {
		return err
	}
	_, state, err := leading(ctx, env, *data)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(env.Stdout, state.Followers)
	}
	if len(state.Followers) == 0 {
		fmt.Fprintln(env.Stdout, "No computer keeps a copy. Add one with bonito follow add.")
		return nil
	}
	rows := make([][]string, len(state.Followers))
	for i, f := range state.Followers {
		rows[i] = []string{f.ID, f.Name, followerSays(f)}
	}
	return table(env.Stdout, []string{"ID", "NAME", "STATE"}, rows)
}

func followerSays(f server.FollowerRow) string {
	switch {
	case f.Connected:
		return fmt.Sprintf("connected, %s behind, %d blocks to send", seconds(f.Behind), f.Blocks)
	case f.Used != nil:
		return "not connected, last seen " + age(*f.Used)
	}
	return "has not connected yet"
}

func seconds(s float64) string { return fmt.Sprintf("%.0f s", s) }

func followRemove(ctx context.Context, env Env, args []string) error {
	fs := flags("follow remove")
	data := fs.String("data", "", dataHelp)
	rest, ok, err := parse(env, fs, args, "follow remove ID", 1)
	if !ok {
		return err
	}
	h, _, err := leading(ctx, env, *data)
	if err != nil {
		return err
	}
	if err := h.ask(ctx, "follow/remove", map[string]string{"id": rest[0]}, nil); err != nil {
		return err
	}
	fmt.Fprintln(env.Stdout, "Removed. It gets nothing more. What it has already copied stays on it.")
	return nil
}

func follow(ctx context.Context, env Env, args []string) error {
	fs := flags("follow")
	data := fs.String("data", "", dataHelp)
	yes := fs.Bool("yes", false, "do not ask")
	takeOver := fs.Bool("take-over", false, "put the copy here in charge, when the other server is lost")
	endAgents := fs.Bool("end-agents", false, "with --take-over, end the access of all agents and sandboxes")
	again := fs.Bool("again", false, "throw the copy away and start from nothing")
	lan := fs.String("lan", "", "once in charge, share with the local network on this `ADDRESS`")
	listen := fs.String("listen", "", "`ADDRESS` to listen on, on this computer only")
	rest, ok, err := parse(env, fs, args, "follow LINK | --take-over | --again", -1)
	if !ok {
		return err
	}
	if n := len(rest); n > 1 || *takeOver && *again || (n == 1) == (*takeOver || *again) {
		return Usagef("type it as: bonito follow LINK, bonito follow --take-over or bonito follow --again")
	}
	h, err := serverAt(ctx, env, *data)
	if err != nil {
		return err
	}
	switch {
	case *takeOver:
		return followTakeOver(ctx, env, h, *yes, *endAgents)
	case *again:
		return followAgain(ctx, env, h, *yes)
	}

	link, err := client.ParseLink(strings.Trim(strings.TrimSpace(rest[0]), `'"`))
	if err != nil {
		return err
	}
	if link.Kind != "follow" {
		return Usagef("that is not a line of bonito follow add.")
	}
	if unencrypted(link.URL) {
		return errors.New("This link is not encrypted, and a copy holds everything. Share the other server with bonito share on and make a new line.")
	}
	if _, follows := store.Follows(h.dir); follows {
		return errors.New("This folder holds a copy already. bonito status says of which server.")
	}
	fmt.Fprintf(env.Stderr, "This computer will keep a copy of the server at %s in %s:\nall drives with their history, all people and the hashes of all tokens. Keep this computer private.\n", clean(link.URL), clean(h.dir))
	if ok, err := agreed(ctx, env, *yes, "Start the copy?"); !ok {
		return err
	}
	if err := os.MkdirAll(h.dir, 0o700); err != nil {
		return err
	}
	_, missing := os.Stat(filepath.Join(h.dir, "bonito.db"))
	if !h.running {
		if managed() {
			return errors.New("Start the service first, with sudo bonito up, then run this again.")
		}
		if errors.Is(missing, os.ErrNotExist) {
			if err := server.Follow(ctx, h.dir, link.URL, link.Fingerprint, link.Code, hostName()); err != nil {
				return err
			}
		}
		run, err := start(ctx, env, h.dir, "--lan", *lan, "--listen", *listen)
		if err != nil {
			return err
		}
		h.url, h.running = run.URL, true
	}
	state, err := h.state(ctx)
	if err != nil {
		return err
	}
	if state.Role != server.Follower {
		err := h.ask(ctx, "follow/this", map[string]string{"url": link.URL, "fingerprint": link.Fingerprint, "code": link.Code, "name": hostName()}, nil)
		if err != nil {
			return err
		}
	}
	fmt.Fprintf(env.Stdout, "Keeping a copy of %s here. bonito status shows how far behind it is.\nIf that server is lost: bonito follow --take-over\n", clean(link.URL))
	return nil
}

func followTakeOver(ctx context.Context, env Env, h here, yes, endAgents bool) error {
	state, follows := store.Follows(h.dir)
	if !follows {
		return errors.New("There is no copy here to take over with.")
	}
	if !state.Whole && !state.TakingOver {
		return errors.New("The copy is not complete yet, so it cannot take over.")
	}
	when := "The copy is from an unknown time."
	if !state.Last.IsZero() {
		when = fmt.Sprintf("The copy was last brought up to date %s, at %s.", age(state.Last), state.Last.Local().Format("15:04:05 on 2 Jan"))
	}
	fmt.Fprintf(env.Stderr, "%s\nWhat was saved on the other server after that is lost.\nAccess and members that were removed since then are back.\nThe other server must not run again: two that lead would each lose changes.\n", when)
	if state.Missing > 0 {
		fmt.Fprintf(env.Stderr, "%d blocks of files were already lost on the other server.\n", state.Missing)
	}
	if ok, err := agreed(ctx, env, yes, "Take over?"); !ok {
		return err
	}
	if !endAgents && !yes && isTerminal(env.Stdin) {
		var err error
		if endAgents, err = ask(ctx, env, "Also end the access of all agents and sandboxes?"); err != nil {
			return err
		}
	}
	if h.running {
		if err := h.ask(ctx, "takeover", map[string]bool{"end_agents": endAgents}, nil); err != nil {
			return err
		}
	} else {
		if managed() {
			return errors.New("Start the service first, with sudo bonito up, then run this again.")
		}
		if err := server.TakeOver(ctx, h.dir, endAgents); err != nil {
			return err
		}
		run, err := start(ctx, env, h.dir)
		if err != nil {
			return err
		}
		h.url, h.running = run.URL, true
	}
	now, err := h.state(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "This server leads now, at %s\n", clean(now.URL))
	if onThisComputer(now.URL) {
		fmt.Fprintln(env.Stdout, "Only this computer can reach it. To let others: bonito share on")
	}
	fmt.Fprintf(env.Stdout, "Sign in on this computer: bonito up\nOn your other computers, which stay signed in: bonito use %s\n", clean(now.URL))
	return nil
}

func followAgain(ctx context.Context, env Env, h here, yes bool) error {
	if _, follows := store.Follows(h.dir); !follows {
		return errors.New("There is no copy here.")
	}
	fmt.Fprintln(env.Stderr, "This throws away the copy here and fetches it from nothing. Until that is done it cannot take over.")
	if ok, err := agreed(ctx, env, yes, "Start over?"); !ok {
		return err
	}
	if !h.running {
		return errors.New("The server here is not running. Start it with bonito up, then run this again.")
	}
	if err := h.ask(ctx, "again", map[string]string{}, nil); err != nil {
		return err
	}
	fmt.Fprintln(env.Stdout, "Started over. bonito status shows how far it is.")
	return nil
}

func move(ctx context.Context, env Env, args []string) error {
	fs := flags("move")
	data := fs.String("data", "", dataHelp)
	yes := fs.Bool("yes", false, "do not ask")
	undo := fs.Bool("undo", false, "let this server lead again")
	rest, ok, err := parse(env, fs, args, "move LINK | --undo", -1)
	if !ok {
		return err
	}
	if len(rest) > 1 || (len(rest) == 1) == *undo {
		return Usagef("type it as: bonito move LINK, with the sign-in link of the new server, or bonito move --undo")
	}
	h, err := serverAt(ctx, env, *data)
	if err != nil {
		return err
	}
	if *undo {
		return moveUndo(ctx, env, h, *yes)
	}
	// The line bonito invite --me prints works as it is.
	link, err := client.ParseLink(strings.Trim(strings.TrimPrefix(strings.TrimSpace(rest[0]), "bonito join "), `'"`))
	if err != nil {
		return err
	}
	if link.Kind != "signin" {
		return Usagef("move takes the sign-in link of the new server, which bonito invite --me makes there.")
	}
	if unencrypted(link.URL) {
		return errors.New("This link is not encrypted, and everything would go over it. Share the new server with bonito share on and make a new link.")
	}
	state, err := h.state(ctx)
	if err != nil {
		return err
	}
	if state.Role == server.Follower {
		return errors.New("This server holds a copy, so it cannot move.")
	}
	fmt.Fprintf(env.Stderr, "Everything on this server goes to %s: all drives with their history, all people and their access.\nThat server leads from then on, and this one only says where to. Writing stops for a moment at the end.\n", clean(link.URL))
	if ok, err := agreed(ctx, env, *yes, "Move everything to "+clean(link.URL)+"?"); !ok {
		return err
	}
	var last server.MoveProgress
	var shown time.Time
	err = server.Local(ctx, h.dir, h.url, "move", map[string]string{"url": link.URL, "fingerprint": link.Fingerprint, "code": link.Code}, nil, func(line []byte) {
		var p server.MoveProgress
		if json.Unmarshal(line, &p) != nil {
			return
		}
		switch p.Stage {
		case "copying":
			if time.Since(shown) >= time.Second {
				shown = time.Now()
				fmt.Fprintf(env.Stderr, "Copying: %s in the last round, %d blocks to send\n", store.Size(p.Bytes), p.Behind)
			}
		case "stopped":
			fmt.Fprintln(env.Stderr, "Writing is stopped for the last round.")
		case "moved":
			fmt.Fprintln(env.Stderr, "Recorded here that the server has moved.")
		}
		last = p
	})
	switch {
	case err != nil:
		return err
	case last.Stage == "done":
		fmt.Fprintf(env.Stdout, "Moved to %s. Writing was stopped for %.1f s.\n", clean(link.URL), last.Stopped.Seconds())
		fmt.Fprintln(env.Stdout, "Computers go there by themselves; browsers sign in once more. bonito status shows which have not come yet.")
		return nil
	case last.Moved:
		return fmt.Errorf("This server has moved, but the new one has not answered that it leads: %s\nIt is told again and again. Keep both running; bonito status shows when it answers.", clean(last.Error))
	case last.Error != "":
		return fmt.Errorf("Nothing moved, and this server goes on: %s", clean(last.Error))
	}
	return errors.New("The server stopped answering during the move. See bonito status.")
}

func moveUndo(ctx context.Context, env Env, h here, yes bool) error {
	told := false
	if h.running {
		state, err := h.state(ctx)
		if err != nil {
			return err
		}
		if state.Role != server.Moved {
			return errors.New("This server has not moved.")
		}
		told = state.Told
		to := clean(state.Moved.URL)
		fmt.Fprintf(env.Stderr, "Make sure the server at %s is off and stays off: two that lead would each lose changes.\n", to)
		if told {
			fmt.Fprintln(env.Stderr, "It has taken over already. What was saved there is not here and will be lost.\nComputers that went there need bonito use with this server's address.")
		}
	} else {
		fmt.Fprintln(env.Stderr, "Make sure the server this one moved to is off and stays off: two that lead would each lose changes.")
	}
	if ok, err := agreed(ctx, env, yes, "Is it off, and should this server lead again?"); !ok {
		return err
	}
	if h.running {
		if err := h.ask(ctx, "move/undo", map[string]string{}, nil); err != nil {
			return err
		}
	} else if err := server.UndoMove(ctx, h.dir); err != nil {
		return err
	}
	fmt.Fprintln(env.Stdout, "This server leads again.")
	return nil
}

func use(ctx context.Context, env Env, args []string) error {
	fs := flags("use")
	name := fs.String("server", "", "the saved `server` whose address changed")
	trust := fs.String("trust", "", "`FINGERPRINT` of the server's own certificate")
	yes := fs.Bool("yes", false, "do not ask")
	rest, ok, err := parse(env, fs, args, "use URL", 1)
	if !ok {
		return err
	}
	address := rest[0]
	if !strings.Contains(address, "://") {
		address = "https://" + address
	}
	address = strings.TrimRight(address, "/")
	if unencrypted(address) {
		return errors.New("The token goes to that address, so it has to start with https://.")
	}
	_, saved, err := openAccount(ctx, env, *name)
	if err != nil {
		return err
	}
	fingerprint := ""
	if strings.HasPrefix(address, "https://") {
		if fingerprint, err = pin(ctx, env, address, strings.TrimSpace(*trust)); err != nil {
			return err
		}
	}
	fmt.Fprintf(env.Stderr, "The sign-in of this computer for %s at %s will be sent to %s from now on.\n", clean(saved.Name), clean(saved.URL), clean(address))
	if ok, err := agreed(ctx, env, *yes, "Use that address?"); !ok {
		return err
	}
	works := func(token string) error {
		_, err := client.New(client.Config{URL: address, Token: token, Fingerprint: fingerprint}).Me(ctx)
		return err
	}
	if err := works(saved.Token); err != nil {
		if api.CodeOf(err) == api.CodeUnauthorized {
			return api.Errorf(api.CodeUnauthorized, "The server at %s does not know this sign-in. Nothing was changed.", address)
		}
		return fmt.Errorf("Nothing was changed: %s", message(err))
	}
	if err := config.Update(env.Getenv, func(c *config.Config) error {
		for i, s := range c.Servers {
			if s.Name == saved.Name || s.URL == saved.URL && s.Fingerprint == saved.Fingerprint && works(s.Token) == nil {
				c.Servers[i].URL, c.Servers[i].Fingerprint = address, fingerprint
			}
		}
		return nil
	}); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "%s is at %s now.\n", clean(saved.Name), clean(address))
	return nil
}

// savedMove keeps the address that a server moved to, for what is signed in to
// it here. The client only says so after the new server has answered.
func savedMove(getenv func(string) string, from config.Server) func(url, fingerprint string) {
	return func(url, fingerprint string) {
		same := func(s config.Server) bool {
			return strings.TrimRight(s.URL, "/") == strings.TrimRight(from.URL, "/") && s.Fingerprint == from.Fingerprint
		}
		var dir string
		config.Update(getenv, func(c *config.Config) error {
			dir = c.Dir()
			for i, s := range c.Servers {
				if same(s) {
					c.Servers[i].MoveTo(url)
					c.Servers[i].Fingerprint = fingerprint
				}
			}
			return nil
		})
		agents, _ := filepath.Glob(filepath.Join(dir, "agents", "*.json"))
		for _, path := range agents {
			c, err := config.Load(getenv)
			if err != nil {
				return
			}
			name := strings.TrimSuffix(filepath.Base(path), ".json")
			if a, err := loadAccess(c, name); err == nil && same(a.Server) {
				a.Server.MoveTo(url)
				a.Server.Fingerprint = fingerprint
				a.save(c, name)
			}
		}
	}
}

// printServerHere says what the server of this computer follows, who follows
// it, or where it went.
func printServerHere(w io.Writer, s *server.State) {
	switch {
	case s == nil:
	case s.Role == server.Follower:
		from := clean(s.From)
		if from == "" {
			from = "the server that moves here"
		}
		fmt.Fprintf(w, "Following: %s\n", from)
		switch {
		case s.Copy == nil:
		case !s.Copy.Whole:
			fmt.Fprintln(w, "Copy: being filled, cannot take over yet")
		case s.Following != nil && !s.Following.Connected:
			fmt.Fprintf(w, "Copy: %s behind, not connected\n", seconds(s.Behind))
		default:
			fmt.Fprintf(w, "Copy: %s behind, %d blocks missing\n", seconds(s.Behind), s.Copy.Missing)
		}
		if s.Following != nil && s.Following.Problem != "" {
			fmt.Fprintf(w, "Problem: %s\n", clean(s.Following.Problem))
		}
		if s.Copy != nil && s.Copy.Refused != "" {
			fmt.Fprintf(w, "Problem: %s\n", clean(s.Copy.Refused))
		}
	case s.Role == server.Moved:
		fmt.Fprintf(w, "Moved to: %s\n", clean(s.Moved.URL))
		if !s.Told {
			fmt.Fprintln(w, "The new server has not answered that it leads yet. Keep both running.")
		}
		if len(s.NotCome) == 0 {
			fmt.Fprintln(w, "Every computer has come to the new server. This one can be turned off.")
			return
		}
		fmt.Fprintf(w, "Not come to the new server yet (%d):\n", len(s.NotCome))
		for _, n := range s.NotCome {
			used := "never used"
			if n.Used != nil {
				used = "last used " + age(*n.Used)
			}
			fmt.Fprintf(w, "  %s, %s of %s, %s\n", clean(n.Label), clean(string(n.Kind)), clean(n.Name), used)
		}
	default:
		printCloud(w, s.Cloud)
		for _, f := range s.Followers {
			fmt.Fprintf(w, "Copy on %s: %s\n", clean(f.Name), followerSays(f))
		}
	}
}

func serverState(ctx context.Context, dir, url string) *server.State {
	ctx, cancel := context.WithTimeout(ctx, statusWait)
	defer cancel()
	state, err := (here{dir: dir, url: url, running: true}).state(ctx)
	if err != nil {
		return nil
	}
	return &state
}
