package cli

import (
	"context"
	"fmt"
	"runtime"
)

// Version is set when a release is built.
var Version = "dev"

func init() {
	Register(Command{
		Name:    "version",
		Summary: "Show which build this is",
		Run: func(_ context.Context, env Env, _ []string) error {
			_, err := fmt.Fprintf(env.Stdout, "bonito %s %s/%s\n", Version, runtime.GOOS, runtime.GOARCH)
			return err
		},
	})
}
