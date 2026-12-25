//go:build !unix

package rust

import "os/exec"

// ownGroup has no process groups here: cancellation kills the command itself.
func ownGroup(*exec.Cmd) {}

func killGroup(*exec.Cmd) {}
