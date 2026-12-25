// Package retry runs a command repeatedly with configurable backoff and preserves its exit code.
package retry

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"time"

	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// Cmd retries an arbitrary command up to Attempts times.
type Cmd struct {
	Attempts int           `default:"3" help:"Maximum number of attempts." name:"attempts"`
	Pause    time.Duration `default:"5s" env:"RETRY_PAUSE" help:"Base pause between attempts." name:"pause"`
	Backoff  string        `default:"linear" enum:"linear,fixed,exponential" help:"Backoff strategy: linear, fixed, or exponential." name:"backoff"`
	Command  []string      `arg:"" help:"Command and arguments to execute (use -- before flags)." passthrough:"partial"`
}

// Help is the detailed help of the command.
func (Cmd) Help() string {
	return "When stdin is a terminal the command stays in toolkit's process group, so that it can read the " +
		"terminal. Otherwise it has a group of its own, which SIGINT, SIGTERM, SIGHUP and SIGQUIT to " +
		"toolkit stop. An uncatchable kill (SIGKILL) of toolkit leaves behind children that ignore the " +
		"interrupt: toolkit cannot stop them any more."
}

// Run executes the command with retries and preserves the last exit code.
func (c *Cmd) Run(rt *runtime.Runtime) error {
	if c.Attempts < 1 {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: errors.New("--attempts must be >= 1")}
	}
	cmdArgs := c.Command
	if len(cmdArgs) > 0 && cmdArgs[0] == "--" {
		cmdArgs = cmdArgs[1:]
	}
	if len(cmdArgs) == 0 {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: errors.New("missing command to execute")}
	}

	lastCode := runtime.ExitFailure
	var lastErr error
	for attempt := 1; attempt <= c.Attempts; attempt++ {
		cmd := proc.Command(rt.Ctx, cmdArgs[0], cmdArgs[1:]...)
		cmd.Relay = true
		cmd.Stdin = rt.Stdin
		cmd.Stdout = rt.Stdout
		cmd.Stderr = rt.Stderr
		cmd.Env = append(os.Environ(), "RETRY_ATTEMPT="+strconv.Itoa(attempt))

		err := cmd.Run()
		if err == nil {
			return nil
		}
		lastErr = err
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			lastCode = runtime.ProcessExitCode(exitErr)
		} else {
			lastCode = runtime.ExitFailure
			_, _ = fmt.Fprintf(rt.Stderr, "retry: %v\n", err)
		}
		if attempt < c.Attempts {
			delay := ComputeDelay(c.Pause, c.Backoff, attempt)
			_, _ = fmt.Fprintf(rt.Stderr, "retry: attempt %d of %d failed (exit %d); sleeping %s\n", attempt, c.Attempts, lastCode, delay)
			if delay > 0 {
				select {
				case <-time.After(delay):
				case <-rt.Ctx.Done():
					return rt.Ctx.Err()
				}
			}
		}
	}
	return &runtime.ExitError{Code: lastCode, Err: lastErr, Printed: true}
}

// ComputeDelay calculates the sleep duration after attempt (1-indexed).
func ComputeDelay(base time.Duration, backoff string, attempt int) time.Duration {
	if base <= 0 {
		return 0
	}
	switch backoff {
	case "fixed":
		return base
	case "exponential":
		shift := attempt - 1
		if shift > 10 {
			shift = 10
		}
		return base * time.Duration(1<<shift)
	default:
		return base * time.Duration(attempt)
	}
}
