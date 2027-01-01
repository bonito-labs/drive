package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/bonito-labs/drive/internal/client"
)

// cloud provision runs on the operator's signed-in machine. Only a drive
// invitation crosses to the customer, never the operator's device sign-in.
func init() {
	register(Command{Name: "cloud provision", Summary: "Create a persistent drive on a server and invite its first co-owner", Run: provisionDrive})
}

func provisionDrive(ctx context.Context, env Env, args []string) error {
	fs := flags("cloud provision")
	server := fs.String("server", "", "saved drive server to provision on")
	asJSON := fs.Bool("json", false, "print the private invitation as JSON")
	rest, ok, err := parse(env, fs, args, "cloud provision NAME [--server SERVER] [--json]", 1)
	if !ok {
		return err
	}
	if err := noAgent(env); err != nil {
		return err
	}
	_, saved, err := openAccount(ctx, env, *server)
	if err != nil {
		return err
	}
	invite, err := client.Provision(ctx, clientConfig(saved), rest[0])
	if err != nil {
		return err
	}
	command, err := joinCommand(invite.URL, "join")
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(env.Stdout, invite)
	}
	fmt.Fprintf(env.Stderr, "Created %s. You remain a co-owner. Send this one-time command privately before %s.\n", clean(rest[0]), invite.Expires.Format(time.RFC3339))
	_, err = fmt.Fprintln(env.Stdout, command)
	return err
}
