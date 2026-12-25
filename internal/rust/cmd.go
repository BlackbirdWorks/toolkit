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
	Fuzz           RustFuzzCmd               `cmd:"" help:"Discover, run, and merge corpora for cargo-fuzz targets."`
	Coverage       RustCoverageCmd           `cmd:"" help:"Merge and report LCOV coverage profiles (cargo llvm-cov)."`
	ExportBinaries release.ExportBinariesCmd `cmd:"" help:"Copy GoReleaser-built binaries into <out>/<triple>/<name>." name:"export-binaries"`
	ImportBinary   release.ImportBinaryCmd   `cmd:"" help:"Place a prebuilt binary into target/<triple>/release/<name> for GoReleaser." name:"import-binary"`
}

// RustFuzzCmd wraps fuzz subcommands with lang defaulted to "rust".
type RustFuzzCmd struct {
	List   RustFuzzListCmd `cmd:"" help:"Discover Rust cargo-fuzz targets."`
	Run    RustFuzzRunCmd  `cmd:"" help:"Run Rust cargo-fuzz targets." name:"run"`
	Corpus fuzz.CorpusCmd  `cmd:"" help:"Manage persisted Rust fuzz corpora."`
}

// RustFuzzListCmd runs fuzz list with lang="rust".
type RustFuzzListCmd struct {
	fuzz.ListCmd
}

// Run forces Lang to "rust" unless explicitly changed and executes fuzz list.
func (c *RustFuzzListCmd) Run(rt *runtime.Runtime) error {
	if c.Lang == "" || c.Lang == "auto" {
		c.Lang = "rust"
	}
	return c.ListCmd.Run(rt)
}

// RustFuzzRunCmd runs fuzz run with lang="rust".
type RustFuzzRunCmd struct {
	fuzz.RunCmd
}

// Run forces Lang to "rust" unless explicitly changed and executes fuzz run.
func (c *RustFuzzRunCmd) Run(rt *runtime.Runtime) error {
	if c.Lang == "" || c.Lang == "auto" {
		c.Lang = "rust"
	}
	return c.RunCmd.Run(rt)
}

// RustCoverageCmd wraps coverage merge/report with format defaulted to "lcov".
type RustCoverageCmd struct {
	Merge  RustCoverageMergeCmd  `cmd:"" help:"Merge LCOV tracefiles."`
	Report RustCoverageReportCmd `cmd:"" help:"Report LCOV coverage and enforce thresholds."`
}

// RustCoverageMergeCmd merges LCOV tracefiles.
type RustCoverageMergeCmd struct {
	coverage.MergeCmd
}

// Run forces Format to "lcov" unless explicitly set and executes merge.
func (c *RustCoverageMergeCmd) Run(rt *runtime.Runtime) error {
	if c.Format == "" || c.Format == "auto" {
		c.Format = "lcov"
	}
	return c.MergeCmd.Run(rt)
}

// RustCoverageReportCmd reports LCOV coverage.
type RustCoverageReportCmd struct {
	coverage.ReportCmd
}

// Run forces Format to "lcov" unless explicitly set and executes report.
func (c *RustCoverageReportCmd) Run(rt *runtime.Runtime) error {
	if c.Format == "" || c.Format == "auto" {
		c.Format = "lcov"
	}
	return c.ReportCmd.Run(rt)
}
