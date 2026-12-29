package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
)

func init() {
	register(Command{Name: "drive", Summary: "List drives", Hidden: true, Run: driveList})
	register(Command{Name: "drive list", Summary: "List drives", Run: driveList})
	register(Command{Name: "drive create", Summary: "Make a new drive", Run: driveCreate})
	register(Command{Name: "drive rename", Summary: "Give a drive another name", Run: driveRename})
	register(Command{Name: "drive delete", Summary: "Delete a drive and everything in it", Run: driveDelete})
}

// isTerminal reports whether a person can be asked. Tests replace it.
var isTerminal = func(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	return !isNull(f, info)
}

func driveList(ctx context.Context, env Env, args []string) error {
	fs := flags("drive list")
	server := fs.String("server", "", "the saved `server` to ask")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, ok, err := parse(env, fs, args, "drive list", 0); !ok {
		return err
	}
	account, _, err := openAsCaller(ctx, env, *server)
	if err != nil {
		return err
	}
	drives, err := account.Drives(ctx)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(env.Stdout, append([]api.DriveInfo{}, drives...))
	}
	if len(drives) == 0 {
		fmt.Fprintln(env.Stdout, "No drives yet. Run bonito drive create NAME.")
		return nil
	}
	rows := make([][]string, len(drives))
	for i, d := range drives {
		access := "read only"
		if d.Write {
			access = "read and write"
		}
		folder := "all"
		if d.Prefix != "" {
			folder = d.Prefix
		}
		rows[i] = []string{d.Name, access, folder, d.ID}
	}
	return table(env.Stdout, []string{"NAME", "ACCESS", "FOLDER", "ID"}, rows)
}

func driveCreate(ctx context.Context, env Env, args []string) error {
	fs := flags("drive create")
	server := fs.String("server", "", "the saved `server` to make it on")
	asJSON := fs.Bool("json", false, "print JSON")
	rest, ok, err := parse(env, fs, args, "drive create NAME", 1)
	if !ok {
		return err
	}
	account, _, err := openAccount(ctx, env, *server)
	if err != nil {
		return err
	}
	d, err := account.CreateDrive(ctx, rest[0])
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(env.Stdout, d)
	}
	fmt.Fprintf(env.Stdout, "Created drive %s.\n", clean(d.Name))
	return nil
}

// namedDrive finds a drive typed as an argument, never the default one.
func namedDrive(ctx context.Context, env Env, server, name string) (api.Account, api.DriveInfo, error) {
	if strings.HasSuffix(name, "/") {
		return nil, api.DriveInfo{}, Usagef("name the drive after the slash.")
	}
	name, err := onDrive(server, name)
	if err != nil {
		return nil, api.DriveInfo{}, err
	}
	return findDrive(ctx, env, name)
}

func driveRename(ctx context.Context, env Env, args []string) error {
	fs := flags("drive rename")
	server := fs.String("server", "", "the saved `server` it is on")
	rest, ok, err := parse(env, fs, args, "drive rename OLD NEW", 2)
	if !ok {
		return err
	}
	account, d, err := namedDrive(ctx, env, *server, rest[0])
	if err != nil {
		return err
	}
	if err := account.RenameDrive(ctx, d.ID, rest[1]); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "Renamed drive %s to %s.\n", clean(d.Name), clean(rest[1]))
	return nil
}

func driveDelete(ctx context.Context, env Env, args []string) error {
	fs := flags("drive delete")
	server := fs.String("server", "", "the saved `server` it is on")
	yes := fs.Bool("yes", false, "delete without asking")
	rest, ok, err := parse(env, fs, args, "drive delete NAME", 1)
	if !ok {
		return err
	}
	if !*yes && !isTerminal(env.Stdin) {
		return errors.New("Nothing was deleted. There is nobody to ask, so add --yes to delete the drive.")
	}
	account, d, err := namedDrive(ctx, env, *server, rest[0])
	if err != nil {
		return err
	}
	name := clean(d.Name)
	if !*yes {
		fmt.Fprintf(env.Stderr, "This deletes drive %s and everything in it.\nType its name to confirm: ", name)
		typed, err := bufio.NewReader(env.Stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if strings.TrimRight(typed, "\r\n") != name {
			return errors.New("Nothing was deleted. The name did not match.")
		}
	}
	if err := account.DeleteDrive(ctx, d.ID); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "Deleted drive %s.\n", name)
	return nil
}
