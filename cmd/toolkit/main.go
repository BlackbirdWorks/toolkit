package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/blackbirdworks/toolkit/internal/cli"
	"github.com/blackbirdworks/toolkit/internal/proc"
)

var (
	version = "dev"
	commit  = ""
	date    = ""
)

func main() {
	proc.SurviveBrokenPipe()
	signals := make(chan os.Signal, 2)
	stopSignals := []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT}
	// a hangup that was ignored at the start stays ignored, as under nohup
	if !signal.Ignored(syscall.SIGHUP) {
		stopSignals = append(stopSignals, syscall.SIGHUP)
	}
	signal.Notify(signals, stopSignals...)
	ctx, stop := proc.NotifyContext(context.Background(), signals, func() { signal.Stop(signals) })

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
