// Package cli wires the Kong command tree for the BlackbirdWorks toolkit CLI.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/alecthomas/kong"

	"github.com/blackbirdworks/toolkit/internal/bench"
	"github.com/blackbirdworks/toolkit/internal/cache"
	"github.com/blackbirdworks/toolkit/internal/check"
	"github.com/blackbirdworks/toolkit/internal/ciok"
	"github.com/blackbirdworks/toolkit/internal/coverage"
	"github.com/blackbirdworks/toolkit/internal/dependabot"
	"github.com/blackbirdworks/toolkit/internal/docker"
	"github.com/blackbirdworks/toolkit/internal/drivercheck"
	"github.com/blackbirdworks/toolkit/internal/fuzz"
	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/ghcmd"
	"github.com/blackbirdworks/toolkit/internal/golang"
	"github.com/blackbirdworks/toolkit/internal/golden"
	"github.com/blackbirdworks/toolkit/internal/lint"
	"github.com/blackbirdworks/toolkit/internal/release"
	"github.com/blackbirdworks/toolkit/internal/retry"
	"github.com/blackbirdworks/toolkit/internal/runner"
	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/rust"
	"github.com/blackbirdworks/toolkit/internal/shard"
	"github.com/blackbirdworks/toolkit/internal/step"
	"github.com/blackbirdworks/toolkit/internal/tool"
)

var errEarlyExit = errors.New("early exit")

// BuildInfo holds version metadata injected via -ldflags.
type BuildInfo struct {
	Version string
	Commit  string
	Date    string
}

type versionFlag bool

func (versionFlag) BeforeReset(ctx *kong.Context, vars kong.Vars) error {
	for _, p := range ctx.Path {
		if p.Flag == nil || p.Flag.Name != "version" {
			continue
		}
		if val, ok := ctx.FlagValue(p.Flag).(versionFlag); ok && bool(val) {
			if _, err := fmt.Fprintln(ctx.Stdout, vars["version"]); err != nil {
				return fmt.Errorf("write version: %w", err)
			}
			return errEarlyExit
		}
	}
	return nil
}

type helpFlag bool

func (helpFlag) BeforeReset(ctx *kong.Context) error {
	for _, p := range ctx.Path {
		if p.Flag == nil || p.Flag.Name != "help" {
			continue
		}
		if val, ok := ctx.FlagValue(p.Flag).(helpFlag); ok && bool(val) {
			if err := ctx.PrintUsage(false); err != nil {
				return fmt.Errorf("print help: %w", err)
			}
			return errEarlyExit
		}
	}
	return nil
}

type rootCLI struct {
	Help        helpFlag        `help:"Show context-sensitive help." name:"help" short:"h"`
	Version     versionFlag     `help:"Print version information and exit." name:"version" short:"v"`
	Rust        rust.Cmd        `cmd:"" help:"Rust-specific CI helpers (pgo, fuzz, coverage)." name:"rust"`
	Go          golang.Cmd      `cmd:"" help:"Go-specific CI helpers (pgo, lint, shard, coverage, fuzz, setup-env, cache-trim, check)." name:"go"`
	Step        step.Cmd        `cmd:"" help:"Soft-failing step runner and warning/summary reporter."`
	Tool        tool.Cmd        `cmd:"" help:"Install pinned, checksum-verified release binaries from a manifest."`
	Runner      runner.Cmd      `cmd:"" help:"Hosted runner maintenance (swap files and disk cleanup)."`
	PGO         rust.PGOCmd     `cmd:"" help:"Rust profile-guided optimisation (alias for 'rust pgo')." name:"pgo"`
	CiOk        ciok.Cmd        `cmd:"" help:"Evaluate GitHub Actions needs JSON as a single required check." name:"ci-ok"`
	Coverage    coverage.Cmd    `cmd:"" help:"Merge Go/LCOV coverage profiles, write reports/Cobertura XML, and enforce floors."`
	Shard       shard.Cmd       `cmd:"" help:"Partition Go packages, tests, and build-tag test groups across shards."`
	Lint        lint.Cmd        `cmd:"" help:"Scope linting to changed Go packages and go.mod-impacted packages."`
	Fuzz        fuzz.Cmd        `cmd:"" help:"Discover and run Go and Rust fuzz targets."`
	Release     release.Cmd     `cmd:"" help:"Release planning, tagging, image tags, version checks, and GHCR cleanup."`
	Dependabot  dependabot.Cmd  `cmd:"" help:"Validate Dependabot updates for safe auto-merge."`
	Check       check.Cmd       `cmd:"" help:"Repository checks: go.sum shape, path changes, and Dockerfiles."`
	Retry       retry.Cmd       `cmd:"" help:"Retry a command with backoff and preserve its exit code."`
	Docker      docker.Cmd      `cmd:"" help:"Parallel image pulls and multi-arch image/archive verification."`
	Cache       cache.Cmd       `cmd:"" help:"Trim local GOCACHE and clean superseded GitHub Actions caches."`
	GitHub      ghcmd.Cmd       `cmd:"" help:"GitHub automation helpers (PR comments, issue sync, Go runner env)." name:"github"`
	Golden      golden.Cmd      `cmd:"" help:"Golden fixture checks."`
	Bench       bench.Cmd       `cmd:"" help:"Benchmark comparison, proving measurements, and PGO training workload."`
	DriverCheck drivercheck.Cmd `cmd:"" help:"Verify an ofrep-providers driver image against the HTTP driver contract." name:"driver-check"`
}

// Main parses args with Kong, dispatches the selected command, and returns a process exit code.
func Main(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout, stderr io.Writer,
	lookupEnv gha.LookupFunc,
	build BuildInfo,
) int {
	if ctx == nil {
		ctx = context.Background()
	}
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}

	var cmd rootCLI
	parser, err := kong.New(
		&cmd,
		kong.Name("toolkit"),
		kong.Description("BlackbirdWorks repository and CI tooling CLI."),
		kong.NoDefaultHelp(),
		kong.Writers(stdout, stderr),
		kong.Vars{"version": formatVersion(build)},
		kong.Exit(func(int) {}),
	)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "toolkit: %v\n", err)
		return runtime.ExitFailure
	}

	if expanded, ok, expErr := expandDispatchArgs(args); ok {
		if expErr != nil {
			_, _ = fmt.Fprintf(stderr, "toolkit: %v\n", expErr)
			return runtime.ExitUsage
		}
		args = expanded
	}

	if len(args) == 0 {
		traceCtx, traceErr := kong.Trace(parser, nil)
		if traceErr != nil {
			_, _ = fmt.Fprintf(stderr, "toolkit: %v\n", traceErr)
			return runtime.ExitFailure
		}
		if printErr := traceCtx.PrintUsage(false); printErr != nil {
			_, _ = fmt.Fprintf(stderr, "toolkit: %v\n", printErr)
			return runtime.ExitFailure
		}
		return runtime.ExitOK
	}

	kctx, err := parser.Parse(args)
	if errors.Is(err, errEarlyExit) {
		return runtime.ExitOK
	}
	if err != nil {
		// Kong invokes parser.Exit for --help after printing usage.
		var parseErr *kong.ParseError
		if errors.As(err, &parseErr) {
			_, _ = fmt.Fprintf(stderr, "toolkit: %v\n", err)
			return runtime.ExitUsage
		}
		_, _ = fmt.Fprintf(stderr, "toolkit: %v\n", err)
		return runtime.ExitFailure
	}

	// If --help was passed, kong prints usage and calls Exit(0) before returning with empty Selected?
	// With custom Exit no-op, verify help flag wasn't requested.
	rt := &runtime.Runtime{
		Ctx:       ctx,
		Stdin:     stdin,
		Stdout:    stdout,
		Stderr:    stderr,
		LookupEnv: lookupEnv,
	}
	kctx.Bind(rt)

	if err := kctx.Run(rt); err != nil {
		if !runtime.IsPrinted(err) {
			_, _ = fmt.Fprintf(stderr, "toolkit: %s\n", runtime.RedactToolPath(err))
		}
		return runtime.ExitCodeOf(err)
	}
	return runtime.ExitOK
}

func formatVersion(build BuildInfo) string {
	v := build.Version
	if v == "" {
		v = "dev"
	}
	var meta []string
	if build.Commit != "" {
		meta = append(meta, "commit "+build.Commit)
	}
	if build.Date != "" {
		meta = append(meta, "built "+build.Date)
	}
	if len(meta) == 0 {
		return "toolkit " + v
	}
	return fmt.Sprintf("toolkit %s (%s)", v, strings.Join(meta, ", "))
}

// ResolveArgv0 maps specialized symlink names (such as toolkit-import-binary) to
// their corresponding subcommand argument prefix so GoReleaser can invoke toolkit directly.
func ResolveArgv0(argv0 string, args []string) []string {
	base := argv0
	if idx := strings.LastIndexAny(base, `/\`); idx >= 0 {
		base = base[idx+1:]
	}
	var prefix []string
	switch strings.TrimSuffix(base, ".exe") {
	case "toolkit-import-binary":
		prefix = []string{"release", "import-binary", "--"}
	case "toolkit-cargo-auditable":
		prefix = []string{"rust", "auditable", "--"}
	default:
		return args
	}
	return append(prefix, args...)
}
