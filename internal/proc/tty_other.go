//go:build !(linux || darwin || dragonfly || freebsd || netbsd || openbsd)

package proc

import "io"

func isTerminal(io.Reader) bool { return false }
