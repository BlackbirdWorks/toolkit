// Package golang groups Go-specific CI commands (PGO, lint, shard, coverage, fuzz, setup-env, cache-trim, check)
// so they can be invoked under `toolkit go ...` and tested as a standalone package.
package golang

import (
	"github.com/blackbirdworks/toolkit/internal/cache"
	"github.com/blackbirdworks/toolkit/internal/check"
	"github.com/blackbirdworks/toolkit/internal/coverage"
	"github.com/blackbirdworks/toolkit/internal/fuzz"
	"github.com/blackbirdworks/toolkit/internal/ghcmd"
	"github.com/blackbirdworks/toolkit/internal/lint"
	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/shard"
)

// Cmd groups all Go-specific toolkit subcommands.
type Cmd struct {
	PGO       PGOCmd              `cmd:"" help:"Go profile-guided optimisation helpers (changed, validate, check, overlap, collect, bench, pr-body, open-pr)."`
	AntlrGen  AntlrGenCmd         `cmd:"" help:"Download verified ANTLR jar, generate Go parser in Docker, strip dummy gotos, and gofmt." name:"antlr-gen"`
	Lint      lint.Cmd            `cmd:"" help:"Scope linting to changed Go packages and go.mod-impacted packages."`
	Shard     shard.Cmd           `cmd:"" help:"Partition Go packages, tests, and build-tag test groups across shards."`
	Coverage  GoCoverageCmd       `cmd:"" help:"Merge and report Go coverage profiles and check PR merge tree."`
	Fuzz      GoFuzzCmd           `cmd:"" help:"Discover and run Go fuzz targets."`
	SetupEnv  ghcmd.SetupGoEnvCmd `cmd:"" help:"Pick a writable disk dir for Go temp/cache files and write GITHUB_ENV." name:"setup-env"`
	CacheTrim cache.TrimCmd       `cmd:"" help:"Delete aged files from GOCACHE without running go clean -cache." name:"cache-trim"`
	Check     GoCheckCmd          `cmd:"" help:"Go repository checks (go.sum shape)."`
}

// GoCoverageCmd wraps coverage subcommands with format defaulted to "go".
type GoCoverageCmd struct {
	Merge     GoCoverageMergeCmd    `cmd:"" help:"Merge Go coverage profiles."`
	Report    GoCoverageReportCmd   `cmd:"" help:"Report Go coverage and enforce floors."`
	CheckHead coverage.CheckHeadCmd `cmd:"" help:"Check whether the PR merge tree matches the PR head tree." name:"check-head"`
}

// GoCoverageMergeCmd merges Go coverage profiles.
type GoCoverageMergeCmd struct {
	coverage.MergeCmd
}

// Run forces Format to "go" unless explicitly set and executes merge.
func (c *GoCoverageMergeCmd) Run(rt *runtime.Runtime) error {
	if c.Format == "" || c.Format == "auto" {
		c.Format = "go"
	}
	return c.MergeCmd.Run(rt)
}

// GoCoverageReportCmd reports Go coverage profiles.
type GoCoverageReportCmd struct {
	coverage.ReportCmd
}

// Run forces Format to "go" unless explicitly set and executes report.
func (c *GoCoverageReportCmd) Run(rt *runtime.Runtime) error {
	if c.Format == "" || c.Format == "auto" {
		c.Format = "go"
	}
	return c.ReportCmd.Run(rt)
}

// GoFuzzCmd wraps fuzz subcommands with lang defaulted to "go".
type GoFuzzCmd struct {
	List GoFuzzListCmd `cmd:"" help:"Discover Go fuzz targets."`
	Run  GoFuzzRunCmd  `cmd:"" help:"Run Go fuzz targets." name:"run"`
}

// GoFuzzListCmd lists Go fuzz targets.
type GoFuzzListCmd struct {
	fuzz.ListCmd
}

// Run forces Lang to "go" unless explicitly changed and executes fuzz list.
func (c *GoFuzzListCmd) Run(rt *runtime.Runtime) error {
	if c.Lang == "" || c.Lang == "auto" {
		c.Lang = "go"
	}
	return c.ListCmd.Run(rt)
}

// GoFuzzRunCmd runs Go fuzz targets.
type GoFuzzRunCmd struct {
	fuzz.RunCmd
}

// Run forces Lang to "go" unless explicitly changed and executes fuzz run.
func (c *GoFuzzRunCmd) Run(rt *runtime.Runtime) error {
	if c.Lang == "" || c.Lang == "auto" {
		c.Lang = "go"
	}
	return c.RunCmd.Run(rt)
}

// GoCheckCmd groups Go-specific checks.
type GoCheckCmd struct {
	GoSum          check.GoSumCmd          `cmd:"" help:"Verify every line of every go.sum has the expected hash shape." name:"gosum"`
	SarifNormalize check.SarifNormalizeCmd `cmd:"" help:"Normalize govulncheck binary-mode SARIF output for code scanning." name:"sarif-normalize"`
}
