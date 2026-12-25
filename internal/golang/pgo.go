package golang

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// PGOCmd groups Go PGO profile helpers.
type PGOCmd struct {
	Changed  ChangedCmd  `cmd:"" help:"Compare a committed and candidate Go PGO profile byte-for-byte."`
	Validate ValidateCmd `cmd:"" help:"Verify a Go PGO profile is non-empty and readable by go tool pprof."`
}

// ChangedCmd reports whether two Go PGO profiles differ byte-for-byte.
type ChangedCmd struct {
	Committed string `arg:"" help:"Path to the committed default.pgo file."`
	Candidate string `arg:"" help:"Path to the newly generated candidate profile."`
}

// Run writes changed=true|false to stdout and GITHUB_OUTPUT.
func (c *ChangedCmd) Run(rt *runtime.Runtime) error {
	newBytes, err := os.ReadFile(c.Candidate)
	if err != nil {
		return fmt.Errorf("read candidate profile %s: %w", c.Candidate, err)
	}
	oldBytes, err := os.ReadFile(c.Committed)
	changed := true
	if err == nil {
		changed = !bytes.Equal(oldBytes, newBytes)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read committed profile %s: %w", c.Committed, err)
	}
	val := "false"
	if changed {
		val = "true"
	}
	_, _ = fmt.Fprintf(rt.Stdout, "changed=%s\n", val)
	return gha.WriteOutput(rt.OutputPath(), "changed", val)
}

// ValidateCmd confirms a Go PGO profile is non-empty and accepted by `go tool pprof`.
type ValidateCmd struct {
	Profile string `arg:"" help:"Path to Go PGO profile to validate."`
	GoCmd   string `default:"go" env:"GOCMD" help:"Go executable to invoke." name:"go-cmd"`
}

// Run checks file existence/non-empty size and runs `go tool pprof -top -nodecount=1`.
func (c *ValidateCmd) Run(rt *runtime.Runtime) error {
	info, err := os.Stat(c.Profile)
	if err != nil {
		return fmt.Errorf("stat profile %s: %w", c.Profile, err)
	}
	if info.IsDir() || info.Size() == 0 {
		return fmt.Errorf("profile %s is empty or a directory", c.Profile)
	}
	goBin := c.GoCmd
	if goBin == "" {
		goBin = "go"
	}
	cmd := proc.Command(rt.Ctx, goBin, "tool", "pprof", "-top", "-nodecount=1", c.Profile)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("validate profile %s via pprof: %w: %s", c.Profile, err, strings.TrimSpace(string(out)))
	}
	_, _ = fmt.Fprintf(rt.Stdout, "valid Go PGO profile: %s (%d bytes)\n", c.Profile, info.Size())
	return nil
}
