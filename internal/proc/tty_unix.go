//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd

package proc

import (
	"io"
	"os"

	"golang.org/x/sys/unix"
)

func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	// not a mode check: /dev/null is a character device too
	_, err := unix.IoctlGetTermios(int(f.Fd()), getTermios)
	return err == nil
}
