// Command hangar is a flight simulator for DevOps.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/cli"
)

func main() { os.Exit(run()) }

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// After the first signal, restore default handling so a second Ctrl-C
	// terminates immediately even if a step ignores cancellation.
	go func() {
		<-ctx.Done()
		stop()
	}()
	return cli.Execute(ctx, os.Args[1:], cli.IOStreams{In: os.Stdin, Out: os.Stdout, ErrOut: os.Stderr}, os.Getenv)
}
