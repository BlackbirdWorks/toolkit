//go:build unix

package proc

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// ownGroup puts cmd in its own process group and makes cancellation interrupt the whole group.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return signalGroup(cmd, syscall.SIGINT) }
}

// shareGroup leaves cmd in this process's group. A signal from the terminal reaches it by itself; another
// cancellation interrupts the child.
func shareGroup(ctx context.Context, cmd *exec.Cmd) {
	cmd.SysProcAttr = nil
	cmd.Cancel = func() error {
		if fromTerminal(ctx) {
			return nil
		}
		return cmd.Process.Signal(syscall.SIGINT)
	}
}

// adopt and release matter only where a group needs a handle.
func adopt(*exec.Cmd) {}

func release(*exec.Cmd) {}

func terminate(cmd *exec.Cmd) { _ = signalGroup(cmd, syscall.SIGTERM) }

func kill(cmd *exec.Cmd) { _ = signalGroup(cmd, syscall.SIGKILL) }

func signalGroup(cmd *exec.Cmd, sig syscall.Signal) error {
	if cmd.Process == nil {
		return nil
	}
	err := syscall.Kill(-cmd.Process.Pid, sig)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}
