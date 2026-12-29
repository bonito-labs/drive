package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/mount"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

// statusMount is a live mount or a closed one with work or a warning left.
type statusMount struct {
	mountState
	Mounted     bool                 `json:"mounted"`
	Login       string               `json:"login,omitempty"` // the server this computer is signed out of
	Error       string               `json:"error,omitempty"`
	Unsent      []string             `json:"unsent,omitempty"` // when it is not mounted
	LastKnown   []vfs.JournalProblem `json:"last_known_problems,omitempty"`
	Interrupted []string             `json:"interrupted,omitempty"` // review IDs, separate from unsent changes
	again       string               // the command that mounts it
	driveID     string               // the original drive or draft, even if its name is reused
}

// lookAtMounts asks every mount of this computer how it is, or with an
// agent only those that show a drive as it sees it.
func lookAtMounts(ctx context.Context, c *config.Config, agent string) []statusMount {
	out := []statusMount{}
	for _, r := range everyMount(c.Dir()) {
		if agent != "" && r.As != agent {
			continue
		}
		m := statusMount{mountState: mountState{Folder: r.Folder, Server: r.Server, Drive: r.Drive, As: r.As}, again: r.command()}
		if r.Token == "" && !slices.ContainsFunc(c.Servers, func(s config.Server) bool { return s.Name == r.Server || s.URL == r.URL }) {
			m.Login = r.URL
		}
		files := filepath.Join(r.state, "files")
		live, on := r.live(ctx)
		ids, warningErr := mount.Interrupted(files)
		m.Interrupted = ids
		if on {
			m.mountState, m.Mounted, m.driveID = live, true, r.DriveID
		} else {
			waiting, err := vfs.InspectWaiting(files)
			m.Unsent, m.LastKnown = waiting.Unsent, waiting.Problems
			switch {
			case errors.Is(err, vfs.ErrBusy) && r.Address == "":
				m.Error = "The folder is busy. Check again in a moment."
			case errors.Is(err, vfs.ErrBusy):
				m.Error = "It does not answer. If that lasts, run bonito unmount --force " + quote(r.Folder) + "."
			case err != nil:
				m.Error = err.Error()
			case r.Address != "":
				m.Error = "It stopped without unmounting."
				if len(m.Unsent) == 0 {
					m.Error += " Run " + r.command() + " to get the folder back."
				}
			case len(m.Unsent) == 0 && len(ids) == 0 && warningErr == nil:
				continue
			}
		}
		if warningErr != nil {
			m.Error = strings.TrimSpace(m.Error + " " + cannotCheckSave)
		}
		out = append(out, m)
	}
	return out
}

func (m statusMount) print(w io.Writer) {
	fmt.Fprintf(w, "\n%s shows %s%s\n", clean(m.Folder), clean(cmp.Or(m.Drive, m.Status.Drive)), asWords(m.As))
	line := func(format string, args ...any) { fmt.Fprintf(w, "  "+format+"\n", args...) }
	printInterruptions(w, m.Interrupted)
	if !m.Mounted {
		if m.Error != "" {
			line("%s", clean(m.Error))
		} else {
			line("Not mounted.")
		}
		login := ""
		if m.Login != "" {
			login = "bonito login " + quote(m.Login) + " and then "
		}
		if len(m.LastKnown) > 0 {
			line("To reopen the folder and check for updates, run %s%s.", login, m.again)
			m.printWaiting(line)
		} else if n := len(m.Unsent); n > 0 {
			line("Not sent yet: %s. Kept on this computer. To send it, run %s%s.", unsentWords(n, m.Unsent), login, m.again)
		}
		return
	}
	if m.Error != "" {
		line("%s", clean(m.Error))
	}
	s := m.Status
	sent := "Everything is saved on the server."
	refused := make([]string, len(s.Problems))
	for i, p := range s.Problems {
		refused[i] = p.Path
	}
	going, paths := s.Unsent-s.Refused-s.Blocked, without(s.UnsentPaths, append(refused, s.BlockedPaths...))
	switch {
	case going > 0:
		sent = "On the way to the server: " + unsentWords(going, paths) + "."
	case len(m.Interrupted) > 0 || m.Error != "":
		sent = ""
	case s.Refused > 0:
		sent = "Everything else is saved on the server."
	}
	switch s.State {
	case vfs.Connected:
		line("%s", strings.TrimSpace("Connected. "+sent))
	case vfs.SignedOut:
		line("Signed out. %s", clean(s.Error))
	case vfs.Closed:
		if parent, _, ok := strings.Cut(m.Drive, "/"); ok {
			target := quote(m.Drive)
			if m.driveID != "" {
				if m.Server != "" {
					parent = m.Server + "/" + parent
				}
				target = quote(m.driveID) + " --drive " + quote(parent)
			}
			line("This draft is closed. If it was dropped, bonito draft reopen %s brings it back.", target)
		} else {
			line("Closed. %s", clean(s.Error))
		}
	default:
		line("Offline, last connected %s. %s", age(s.Since), clean(s.Error))
	}
	if s.State != vfs.Connected && going > 0 {
		line("Not sent yet: %s. Kept here, and sent once this computer is connected again.", unsentWords(going, paths))
	}
	if isDraft(m.Drive) && s.State != vfs.Closed {
		line("%s", draftWords)
	}
	if s.Full {
		line("The disk of this computer is full. Nothing more can be saved in this folder until there is room.")
	}
	if s.ReadOnly {
		line("You can read this drive, not change it.")
	}
	for _, p := range s.Problems {
		line("Cannot save %s: %s", clean(p.Path), clean(p.Message))
	}
	if more := s.Refused - len(s.Problems); more > 0 {
		line("Cannot save %s more.", counted(more, "file"))
	}
	if s.Blocked > 0 {
		line("Waiting on a folder change: %s.", unsentWords(s.Blocked, s.BlockedPaths))
	}
	for _, h := range s.Held {
		line("A delete of %s waits for a person, as Bonito asks before many files go. To delete: bonito approve %s. To keep: bonito approve --refuse %s", counted(h.Files, "file"), clean(h.ID), clean(h.ID))
	}
	for i, path := range s.Conflicts {
		if i == 0 {
			line("Two people changed the same file. Take what you need from the copy, then delete it:")
		}
		line("  %s", clean(path))
	}
	for _, pair := range s.Reused {
		line("%s is a separate file. The previous file moved to %s. Check both before editing.", quote(pair.Path), quote(pair.Moved))
	}
	if len(s.Hidden) > 0 {
		line("Not shown here: %s. Git would take the folder for a repository and run programs that it names.", listed(len(s.Hidden), s.Hidden))
	}
	if s.Local > 0 {
		line("Only on this computer: %s.", listed(s.Local, s.LocalPaths))
	}
}

// printWaiting groups identical advice, keeping all paths in the JSON report.
func (m statusMount) printWaiting(line func(string, ...any)) {
	var ordinary, messages []string
	paths := map[string][]string{}
	problems := m.LastKnown
	for _, path := range m.Unsent {
		// Both lists are sorted. An earlier withdrawal can have the
		// same path as a new save, so remove only one occurrence.
		if len(problems) == 0 || problems[0].Path != path {
			ordinary = append(ordinary, path)
			continue
		}
		message := problems[0].Message
		problems = problems[1:]
		if paths[message] == nil {
			messages = append(messages, message)
		}
		paths[message] = append(paths[message], path)
	}
	for _, message := range messages {
		group := paths[message]
		line("%s: %s", listed(len(group), group), clean(message))
	}
	if len(ordinary) > 0 {
		line("Not sent yet: %s. Kept on this computer. Bonito will retry when connected.", unsentWords(len(ordinary), ordinary))
	}
}

const cannotCheckSave = "Bonito could not check how the last mount ended. Check your last save."

func (r mountRecord) warnInterrupted(w io.Writer) bool {
	if r.state == "" {
		return false
	}
	ids, err := mount.Interrupted(filepath.Join(r.state, "files"))
	printInterruptions(w, ids)
	if err != nil {
		fmt.Fprintln(w, cannotCheckSave)
	}
	return err != nil || len(ids) > 0
}

func printInterruptions(w io.Writer, ids []string) {
	if len(ids) == 0 {
		return
	}
	fmt.Fprintln(w, "  Bonito could not verify a clean unmount. Check your last save. It may not have reached Bonito.")
	for _, id := range ids {
		fmt.Fprintf(w, "  After checking, dismiss this warning with bonito status --reviewed %s\n", id)
	}
}

func reviewMount(w io.Writer, dir, id string, undo bool) error {
	var change func() error
	var folder string
	// A damaged record must not hide another match. Look for the marker
	// first, without following links into a different mount's state.
	base := filepath.Join(dir, mountsFolder)
	unsafe := errors.New("Cannot verify the saved mounts. No warning was changed.")
	if info, err := os.Lstat(base); err != nil || !info.IsDir() {
		return unsafe
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return unsafe
	}
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 {
			return unsafe
		}
		if !entry.IsDir() {
			continue
		}
		state := filepath.Join(base, entry.Name())
		files := filepath.Join(state, "files")
		if info, err := os.Lstat(files); os.IsNotExist(err) {
			continue
		} else if err != nil || !info.IsDir() {
			return unsafe
		}
		found, err := mount.FindReview(files, id, undo)
		if err != nil {
			return err
		}
		if found == nil {
			continue
		}
		if change != nil {
			return errors.New("More than one folder has this warning. Nothing was changed.")
		}
		if info, err := os.Lstat(filepath.Join(state, mountFile)); err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
			return unsafe
		}
		r, err := readMount(state)
		if err != nil || r.Folder == "" || r.DriveID == "" || entry.Name() != mountKey(r.DriveID, r.Prefix, r.who()) {
			return unsafe
		}
		change, folder = found, clean(r.Folder)
	}
	if change == nil {
		return errors.New("No matching warning. Run bonito status to check.")
	}
	if err := change(); err != nil {
		return err
	}
	if undo {
		fmt.Fprintf(w, "Restored the warning for %s.\n", folder)
	} else {
		fmt.Fprintf(w, "Dismissed the warning for %s. To restore it, run bonito status --undo-review %s\n", folder, id)
	}
	return nil
}
