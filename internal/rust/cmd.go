// Package rust groups Rust-specific CI commands (PGO, fuzz, LCOV coverage)
// so they can be invoked under `toolkit rust ...` and tested as a standalone package.
package rust

import (
	"github.com/blackbirdworks/toolkit/internal/coverage"
	"github.com/blackbirdworks/toolkit/internal/fuzz"
	"github.com/blackbirdworks/toolkit/internal/release"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// Cmd groups all Rust-specific toolkit subcommands.
type Cmd struct {
	PGO            PGOCmd                    `cmd:"" help:"Rust profile-guided optimisation (instrument, train, build, ship, check, measure, adopt)."`
	Fuzz           FuzzCmd                   `cmd:"" help:"Discover, run, and merge corpora for cargo-fuzz targets."`
	Coverage       CoverageCmd               `cmd:"" help:"Merge and report LCOV coverage profiles (cargo llvm-cov)."`
	ExportBinaries release.ExportBinariesCmd `cmd:"" help:"Copy GoReleaser-built binaries into <out>/<triple>/<name>." name:"export-binaries"`
	ImportBinary   release.ImportBinaryCmd   `cmd:"" help:"Place a prebuilt binary into target/<triple>/release/<name> for GoReleaser." name:"import-binary"`
	Auditable      AuditableCmd              `cmd:"" help:"Run cargo auditable for a release tool that calls cargo (also as toolkit-cargo-auditable)."`
}

// FuzzCmd wraps fuzz subcommands with lang defaulted to "rust".
type FuzzCmd struct {
	List   FuzzListCmd    `cmd:"" help:"Discover Rust cargo-fuzz targets."`
	Run    FuzzRunCmd     `cmd:"" help:"Run Rust cargo-fuzz targets." name:"run"`
	Corpus fuzz.CorpusCmd `cmd:"" help:"Manage persisted Rust fuzz corpora."`
}

// FuzzListCmd runs fuzz list with lang="rust".
type FuzzListCmd struct {
	fuzz.ListCmd
}

// Run forces Lang to "rust" unless explicitly changed and executes fuzz list.
func (c *FuzzListCmd) Run(rt *runtime.Runtime) error {
	if c.Lang == "" || c.Lang == "auto" {
		c.Lang = "rust"
	}
	return c.ListCmd.Run(rt)
}

// FuzzRunCmd runs fuzz run with lang="rust".
type FuzzRunCmd struct {
	fuzz.RunCmd
}

// Run forces Lang to "rust" unless explicitly changed and executes fuzz run.
func (c *FuzzRunCmd) Run(rt *runtime.Runtime) error {
	if c.Lang == "" || c.Lang == "auto" {
		c.Lang = "rust"
	}
	return c.RunCmd.Run(rt)
}

// CoverageCmd wraps coverage merge/report with format defaulted to "lcov".
type CoverageCmd struct {
	Merge  CoverageMergeCmd  `cmd:"" help:"Merge LCOV tracefiles."`
	Report CoverageReportCmd `cmd:"" help:"Report LCOV coverage and enforce thresholds."`
	Test   CoverageTestCmd   `cmd:"" help:"Run one instrumented test job and write its lcov file."`
}

// CoverageMergeCmd merges LCOV tracefiles.
type CoverageMergeCmd struct {
	coverage.MergeCmd
}

// Run forces Format to "lcov" unless explicitly set and executes merge.
func (c *CoverageMergeCmd) Run(rt *runtime.Runtime) error {
	if c.Format == "" || c.Format == "auto" {
		c.Format = "lcov"
	}
	return c.MergeCmd.Run(rt)
}

// CoverageReportCmd reports LCOV coverage.
type CoverageReportCmd struct {
	coverage.ReportCmd
}

// Run forces Format to "lcov" unless explicitly set and executes report.
func (c *CoverageReportCmd) Run(rt *runtime.Runtime) error {
	if c.Format == "" || c.Format == "auto" {
		c.Format = "lcov"
	}
	return c.ReportCmd.Run(rt)
}
