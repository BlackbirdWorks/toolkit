package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/blackbirdworks/toolkit/internal/cli"
)

var (
	version = "dev"
	commit  = ""
	date    = ""
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)

	code := cli.Main(
		ctx,
		cli.ResolveArgv0(os.Args[0], os.Args[1:]),
		os.Stdin,
		os.Stdout,
		os.Stderr,
		os.LookupEnv,
		cli.BuildInfo{Version: version, Commit: commit, Date: date},
	)

	stop()
	os.Exit(code)
}
