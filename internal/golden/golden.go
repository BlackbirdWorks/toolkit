// Package golden checks the manifest of a repository's golden fixtures: every fixture is named by one
// manifest entry, every entry names a fixture, and the recorded fixtures are the ones a drift run compared.
package golden

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// Cmd groups golden fixture subcommands.
type Cmd struct {
	Manifest ManifestCmd `cmd:"" help:"Check the golden fixture manifest against the tracked files."`
	Drift    DriftCmd    `cmd:"" help:"Run the recorders and report the fixtures that differ."`
	Refresh  RefreshCmd  `cmd:"" help:"Run the recorders and write the fixtures that differ."`
	Copy     CopyCmd     `cmd:"" help:"Copy shared files from a pinned git checkout, apply replacements, and write or check a SHA-256 manifest."`
}

// ManifestCmd checks a manifest of golden fixtures.
type ManifestCmd struct {
	Config   string `required:"" help:"YAML file naming the fixture files and the manifest." name:"config"`
	Root     string `default:"." help:"Repository root that the paths of the config are relative to." name:"root"`
	Compared string `help:"File of compared paths, one per line: they must be the recorded files." name:"compared"`
	JSON     bool   `help:"Write the result as JSON on stdout." name:"json"`
}

// Run checks the manifest. It exits 1 on any problem and 2 when the config or manifest cannot be used.
func (c *ManifestCmd) Run(rt *runtime.Runtime) error {
	report, err := c.check(rt.Ctx)
	if err != nil {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: err}
	}

	if c.JSON {
		enc := json.NewEncoder(rt.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return fmt.Errorf("write report: %w", err)
		}
	} else {
		for _, p := range report.Problems {
			gha.ErrorAnnotation(rt.Stderr, "", p.Message)
		}
		if _, err := fmt.Fprintf(rt.Stdout, "manifest: %d recorded files, %d others, %d problems\n",
			report.Recorded, report.Others, len(report.Problems)); err != nil {
			return fmt.Errorf("write summary: %w", err)
		}
	}

	if len(report.Problems) > 0 {
		return &runtime.ExitError{
			Code: runtime.ExitFailure, Err: errors.New("golden manifest check failed"), Printed: true,
		}
	}
	return nil
}
