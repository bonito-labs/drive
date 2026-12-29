// Bonito is a shared drive for people and agents, in one binary.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/bonito-labs/drive/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := cli.Main(ctx, os.Args[1:])
	stop()
	os.Exit(status)
}
