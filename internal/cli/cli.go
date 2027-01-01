// Package cli holds the bonito commands. Each command group lives in its own
// file and registers itself, so sections do not edit each other's files.
package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
)

// Env is what a command may touch. Tests replace it.
type Env struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Getenv         func(string) string
}

// Command is one subcommand.
type Command struct {
	Name    string // such as "mount" or "token create"
	Summary string // one line, starts with a verb
	Hidden  bool
	Run     func(ctx context.Context, env Env, args []string) error
}

var commands []Command

// Register adds a command. Call it from init.
func Register(c Command) { commands = append(commands, c) }

// ErrUsage makes the process exit with status 2 after its message.
var ErrUsage = errors.New("usage")

// Usagef reports a mistake in how the command was typed.
func Usagef(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrUsage, fmt.Sprintf(format, args...))
}

// Exit statuses that scripts can rely on.
const (
	ExitFailed   = 1 // also: grep and find saw nothing
	ExitUsage    = 2
	ExitNotFound = 3
	ExitConflict = 4 // someone else changed it, or something is already there
	ExitDenied   = 5
	ExitHeld     = 6 // a person has to approve it first
)

// Exit gives an error its own exit status. A nil err exits without a message.
func Exit(status int, err error) error { return &exitError{status, err} }

type exitError struct {
	status int
	err    error
}

func (e *exitError) Error() string {
	if e.err == nil {
		return "exit status " + strconv.Itoa(e.status)
	}
	return e.err.Error()
}

func (e *exitError) Unwrap() error { return e.err }

func exitStatus(err error) int {
	var exit *exitError
	if errors.As(err, &exit) {
		return exit.status
	}
	switch api.CodeOf(err) {
	case api.CodeNotFound:
		return ExitNotFound
	case api.CodeStale, api.CodeExists:
		return ExitConflict
	case api.CodeUnauthorized, api.CodeForbidden:
		return ExitDenied
	case api.CodeHeld:
		return ExitHeld
	}
	return ExitFailed
}

func message(err error) string {
	var refusal *api.Error
	if errors.As(err, &refusal) && err == error(refusal) {
		return refusal.Message
	}
	return err.Error()
}

// Main runs the command line and returns the exit status.
func Main(ctx context.Context, args []string) int {
	env := Env{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Getenv: os.Getenv}
	return run(ctx, env, args)
}

func run(ctx context.Context, env Env, args []string) int {
	if len(args) > 1 && args[0] == "help" {
		args = append(slices.Clone(args[1:]), "--help")
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		out := bufio.NewWriter(env.Stdout)
		help(out)
		if err := out.Flush(); err != nil {
			fmt.Fprintf(env.Stderr, "bonito help: %v\n", err)
			return ExitFailed
		}
		return 0
	}
	command, rest, ok := find(args)
	if !ok {
		fmt.Fprintf(env.Stderr, "bonito: there is no %q command. Run bonito help.\n", args[0])
		return 2
	}
	env, done, err := asService(command.Name, env)
	if err == nil {
		err = serviceHint(command.Run(ctx, env, rest), managed() && os.Geteuid() == 0)
		if failed := done(); err == nil {
			err = failed
		}
	}
	switch {
	case err == nil:
		return 0
	case errors.Is(err, ErrUsage):
		fmt.Fprintf(env.Stderr, "bonito %s: %s\n", command.Name, strings.TrimPrefix(err.Error(), "usage: "))
		return ExitUsage
	default:
		var exit *exitError
		if !errors.As(err, &exit) || exit.err != nil {
			fmt.Fprintf(env.Stderr, "bonito %s: %s\n", command.Name, message(err))
		}
		return exitStatus(err)
	}
}

// serviceHint replaces "not signed in" for root on a computer whose server runs
// as a service: open, mount and connect use root's own sign-ins, and bonito up
// would not give it one.
func serviceHint(err error, rootOfService bool) error {
	if rootOfService && errors.Is(err, config.ErrNoServer) {
		return errors.New("The server here runs as a service, and root is not signed in to it for this command. Run bonito invite --me, then the bonito join line it prints.")
	}
	return err
}

// find prefers the longest command name that matches.
func find(args []string) (Command, []string, bool) {
	for words := min(3, len(args)); words > 0; words-- {
		name := strings.Join(args[:words], " ")
		for _, c := range commands {
			if c.Name == name {
				return c, args[words:], true
			}
		}
	}
	return Command{}, nil, false
}

func help(w io.Writer) {
	fmt.Fprint(w, "Bonito Drive: a self-hosted shared filesystem for AI agents.\n\nCommands:\n")
	sorted := slices.SortedFunc(slices.Values(commands), func(a, b Command) int { return strings.Compare(a.Name, b.Name) })
	for _, c := range sorted {
		if !c.Hidden {
			fmt.Fprintf(w, "  %-18s %s\n", c.Name, c.Summary)
		}
	}
	if runtime.GOOS == "windows" {
		fmt.Fprint(w, "\nOn Windows, run bonito open for the browser or use the command line.\n"+
			"Folder mounting and automatic startup at Windows sign-in are unavailable.\n"+
			"Undo cannot separate writers who share a Bonito sign-in. Run bonito connect AGENT for each agent.\n"+
			"See WINDOWS.txt in the Windows ZIP for upgrades and removal.\n")
	} else {
		fmt.Fprint(w, "\nUndo cannot separate writers who share a folder or sign-in. Give each agent its own:\n"+
			"bonito connect AGENT, then bonito mount --as AGENT DRIVE FOLDER.\n")
	}
	fmt.Fprint(w, "\nRun bonito COMMAND --help for its options.\n")
}
