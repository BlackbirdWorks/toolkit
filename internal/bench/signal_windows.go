//go:build windows

package bench

import "os"

func sendTerm(p *os.Process) error {
	if p == nil {
		return nil
	}
	return p.Kill()
}
