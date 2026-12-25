//go:build !unix

package proc

import "os/exec"

// There are no process groups here: cancellation kills the command itself.
func ownGroup(*exec.Cmd) {}

func terminate(*exec.Cmd) {}

func kill(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
