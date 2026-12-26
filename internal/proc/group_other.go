//go:build !unix && !windows

package proc

import (
	"context"
	"os/exec"
)

// There are no process groups here: cancellation kills the command itself.
func ownGroup(*exec.Cmd) {}

func shareGroup(context.Context, *exec.Cmd) {}

func adopt(*exec.Cmd) {}

func release(*exec.Cmd) {}

func terminate(*exec.Cmd) {}

func kill(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
