// Package coverage merges Go coverage profiles, computes line/statement/diff coverage,
// writes Cobertura XML and Markdown summaries, and enforces thresholds.
package coverage

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// Cmd groups coverage subcommands.
type Cmd struct {
	Merge     MergeCmd     `cmd:"" help:"Merge multiple Go coverage profiles by summing duplicate block counts."`
	Report    ReportCmd    `cmd:"" help:"Merge profiles, apply exclusions, write Cobertura/Markdown reports, and enforce floors."`
	CheckHead CheckHeadCmd `cmd:"" help:"Check whether the checked-out PR merge tree matches the PR head tree." name:"check-head"`
}

// MergeCmd merges Go or LCOV coverage profiles into one deduplicated profile.
type MergeCmd struct {
	Profiles   []string `arg:"" help:"Coverage profile files, globs, or directories."`
	Output     string   `help:"Output file path (default: stdout)." name:"output" short:"o"`
	StrictMode bool     `help:"Fail if Go input profiles declare differing coverage modes." name:"strict-mode"`
	Format     string   `default:"auto" enum:"auto,go,lcov" help:"Input format: auto, go, or lcov." name:"format"`
}

// Run executes coverage profile merging.
func (c *MergeCmd) Run(rt *runtime.Runtime) error {
	paths, err := ExpandProfilesWithFormat(c.Profiles, c.Format)
	if err != nil {
		return err
	}
	format, err := DetectFormat(c.Format, paths)
	if err != nil {
		return err
	}
	if format == "lcov" {
		lcovData, lErr := ReadLCOVFiles(paths)
		if lErr != nil {
			return lErr
		}
		if c.Output == "" {
			return WriteLCOV(rt.Stdout, lcovData)
		}
		if err := os.MkdirAll(filepath.Dir(c.Output), 0o755); err != nil {
			return fmt.Errorf("create output directory: %w", err)
		}
		f, err := os.Create(c.Output)
		if err != nil {
			return fmt.Errorf("create %s: %w", c.Output, err)
		}
		writeErr := WriteLCOV(f, lcovData)
		closeErr := f.Close()
		if writeErr != nil {
			return writeErr
		}
		return closeErr
	}

	bc, err := readProfiles(paths, nil, c.StrictMode)
	if err != nil {
		return err
	}
	if c.Output == "" {
		return writeMergedProfile(rt.Stdout, bc.mode, bc, false, nil)
	}
	if err := os.MkdirAll(filepath.Dir(c.Output), 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	f, err := os.Create(c.Output)
	if err != nil {
		return fmt.Errorf("create %s: %w", c.Output, err)
	}
	writeErr := writeMergedProfile(f, bc.mode, bc, false, nil)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

// CheckHeadCmd checks whether HEAD^{tree} matches HEAD^2^{tree} on pull_request events.
type CheckHeadCmd struct {
	Event string `env:"GITHUB_EVENT_NAME" help:"GitHub event name (checks only on pull_request)." name:"event"`
	Dir   string `default:"." help:"Git repository directory." name:"dir"`
}

// Run executes the PR head tree check and writes head-tested to GITHUB_OUTPUT.
func (c *CheckHeadCmd) Run(rt *runtime.Runtime) error {
	headTested := true
	if c.Event == "pull_request" {
		headTree, err := gitRevParse(rt, c.Dir, "HEAD^{tree}")
		if err != nil {
			return fmt.Errorf("resolve HEAD tree: %w", err)
		}
		prTree, err := gitRevParse(rt, c.Dir, "HEAD^2^{tree}")
		if err != nil {
			return fmt.Errorf("resolve PR head tree (HEAD^2^{tree}): %w", err)
		}
		if headTree != prTree {
			headTested = false
			gha.NoticeAnnotation(
				rt.Stdout,
				"tested merge commit differs from the PR head (branch not up to date); native coverage upload skipped",
			)
		}
	}
	val := "true"
	if !headTested {
		val = "false"
	}
	_, _ = fmt.Fprintf(rt.Stdout, "head-tested=%s\n", val)
	return gha.WriteOutput(rt.OutputPath(), "head-tested", val)
}

func gitRevParse(rt *runtime.Runtime, dir, rev string) (string, error) {
	cmd := proc.Command(rt.Ctx, "git", "-C", dir, "rev-parse", rev)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
