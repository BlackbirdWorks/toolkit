//go:build !windows

package bench

import (
	"os"
	"syscall"
)

func sendTerm(p *os.Process) error {
	if p == nil {
		return nil
	}
	return p.Signal(syscall.SIGTERM)
}
