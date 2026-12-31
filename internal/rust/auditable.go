package rust

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// AuditableCmd stands in for cargo in a release tool that calls `<tool> <command> --target=<triple> [flags...]`
// and builds through cargo-auditable, which needs its own name before the build subcommand.
type AuditableCmd struct {
	Args []string `arg:"" optional:"" help:"Cargo subcommand (build, zigbuild, ...) and its arguments." passthrough:"partial"`
}

// Run executes `cargo auditable <args>` with the streams and the exit status of cargo.
func (c *AuditableCmd) Run(rt *runtime.Runtime) error {
	args := c.Args
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	cargo, _ := rt.LookupEnv("CARGO")
	argv, err := AuditableArgv(cargo, args)
	if err != nil {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: err}
	}

	cmd := proc.Command(rt.Ctx, argv[0], argv[1:]...)
	cmd.Relay = true
	cmd.Stdin, cmd.Stdout, cmd.Stderr = rt.Stdin, rt.Stdout, rt.Stderr
	err = cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		// cargo has said what is wrong
		return &runtime.ExitError{Code: runtime.ProcessExitCode(exitErr), Err: err, Printed: true}
	case err != nil:
		return fmt.Errorf("run cargo: %w", err)
	}
	return nil
}

// AuditableArgv returns the command line that builds args through cargo-auditable: cargo (or "cargo" when
// empty), "auditable", then args as they are. The first argument has to be the cargo subcommand; a missing
// one is an error, never a guess.
func AuditableArgv(cargo string, args []string) ([]string, error) {
	if len(args) == 0 {
		return nil, errors.New("no cargo subcommand: want <command> [arguments...], such as build or zigbuild")
	}
	if first := args[0]; first == "" || strings.HasPrefix(first, "-") || strings.HasPrefix(first, "+") {
		return nil, fmt.Errorf("want the cargo subcommand (such as build or zigbuild) first, got %q", first)
	}
	if cargo == "" {
		cargo = "cargo"
	}
	return append([]string{cargo, "auditable"}, args...), nil
}
