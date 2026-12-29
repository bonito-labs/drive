package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func init() {
	register(Command{Name: "down", Summary: "Stop the server on this computer", Run: down})
}

var errInstance = errors.New("Cannot verify this server instance. Nothing was stopped. Run bonito status to check which server is running.")

func down(ctx context.Context, env Env, args []string) error {
	fs := flags("down")
	data := fs.String("data", "", "`FOLDER` of the server to stop (default: the Bonito folder of this computer)")
	noLogin := fs.Bool("no-login", false, "also do not start at the next login")
	var instance string
	fs.Func("if-instance", "stop only the server with this `ID` from up --json (requires --data)", func(id string) error {
		if id == "" {
			return errors.New("supply the server instance from up --json")
		}
		instance = id
		return nil
	})
	if _, ok, err := parse(env, fs, args, "down [options]", 0); !ok {
		return err
	}
	if instance == "" {
		if handled, err := serviceDown(ctx, env, *data); handled || err != nil {
			return err
		}
	} else if *data == "" {
		return Usagef("use --if-instance with --data from bonito up --json.")
	}
	dir, err := dataFolder(env, *data)
	if err != nil {
		return err
	}
	home, err := configDir(env)
	if err != nil && (*noLogin || *data == "") {
		return err
	}
	if *noLogin && instance == "" {
		if err := disableLogin(ctx, env); err != nil {
			return err
		}
	}
	// The login job starts no server while this holds the lock, and none after.
	if _, err := os.Stat(dir); err == nil || instance != "" {
		lock, err := waitLock(filepath.Join(dir, "up.lock"))
		if err != nil {
			return err
		}
		defer lock.Close()
	}
	var guarded runInfo
	if instance != "" {
		var ok bool
		guarded, ok = running(ctx, dir)
		if !ok || guarded.Instance != instance || guarded.PID <= 0 || !processAlive(guarded.PID) {
			return errInstance
		}
		if *noLogin {
			if err := disableLogin(ctx, env); err != nil {
				return err
			}
		}
	}
	var next string
	if home != "" {
		if s := readAutostart(home); s.Server == dir {
			if err := changeAutostart(home, func(s *autostart) { s.Down = true }); err != nil {
				return err
			}
			if s.on() {
				next = " It starts again at your next login; to turn that off: bonito down --no-login"
			}
		}
	}
	run, ok := running(ctx, dir)
	if instance != "" && (!ok || run.Instance != instance || run.PID != guarded.PID) {
		return errInstance
	}
	if !ok {
		if run.PID > 0 && processAlive(run.PID) {
			return fmt.Errorf("The server does not answer at %s. If process %d is a stuck bonito, end it yourself. Nothing was stopped.", clean(run.URL), run.PID)
		}
		os.Remove(filepath.Join(dir, runFile))
		fmt.Fprintln(env.Stdout, "No server is running."+next)
		if *noLogin {
			fmt.Fprintln(env.Stdout, "Bonito will not start when you log in.")
		}
		return nil
	}
	if err := stopProcess(run.PID); err != nil {
		return fmt.Errorf("Cannot stop process %d: %w", run.PID, err)
	}
	for deadline := time.Now().Add(15 * time.Second); processAlive(run.PID); {
		if time.Now().After(deadline) {
			return errors.New("The server has not stopped yet. Run bonito status in a moment.")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	// A server that was ended at once leaves this behind.
	if instance == "" || sameInstance(dir, instance) {
		os.Remove(filepath.Join(dir, runFile))
	}
	switch {
	case next != "":
		fmt.Fprintln(env.Stdout, "Stopped the server."+next)
	case *noLogin:
		fmt.Fprintln(env.Stdout, "Stopped the server. It will not start when you log in. Start it again with bonito up.")
	default:
		fmt.Fprintln(env.Stdout, "Stopped the server. Start it again with bonito up.")
	}
	return nil
}

func sameInstance(dir, instance string) bool {
	current, err := readRun(dir)
	return err == nil && current.Instance == instance
}
