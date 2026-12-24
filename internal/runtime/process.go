package runtime

import (
	"errors"
	"io/fs"
	"os/exec"
	"strings"
	"syscall"
)

// signalExitBase is what shells add to a signal number to form an exit status.
const signalExitBase = 128

// ProcessExitCode returns the exit status a shell reports for err, so 128+signal for a killed process.
func ProcessExitCode(err *exec.ExitError) int {
	if status, ok := err.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return signalExitBase + int(status.Signal())
	}
	return err.ExitCode()
}

// RedactToolPath returns the message of err without the path of a program that could not be started.
// That path may come from an environment variable holding something else, such as a token.
func RedactToolPath(err error) string {
	msg := err.Error()
	var execErr *exec.Error
	if errors.As(err, &execErr) {
		msg = strings.ReplaceAll(msg, execErr.Error(), "exec: "+execErr.Err.Error())
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) && pathErr.Op == "fork/exec" {
		msg = strings.ReplaceAll(msg, pathErr.Error(), "fork/exec: "+pathErr.Err.Error())
	}
	return msg
}
