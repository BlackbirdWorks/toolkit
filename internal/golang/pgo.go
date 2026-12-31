package golang

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

var (
	pgoSettingRe  = regexp.MustCompile(`(?m)^\s+build\s+-pgo=(.+?)\s*$`)
	pgoSamplesRe  = regexp.MustCompile(`(?m)^Showing nodes accounting for ([0-9.]+)[a-zA-Z%]*, `)
	pgoFlatHdrRe  = regexp.MustCompile(`^\s*flat\s+flat%`)
	pgoDurationRe = regexp.MustCompile(`(?m)^Duration:.*Total samples = ([^ ]+) `)
)

// PGOCmd groups Go PGO profile helpers.
type PGOCmd struct {
	Changed  ChangedCmd  `cmd:"" help:"Compare a committed and candidate Go PGO profile byte-for-byte."`
	Validate ValidateCmd `cmd:"" help:"Verify a Go PGO profile is non-empty and readable by go tool pprof."`
	Check    CheckCmd    `cmd:"" help:"Verify a Go binary was built with a PGO profile."`
	Overlap  OverlapCmd  `cmd:"" help:"Compute top-N flat function overlap between two Go PGO profiles."`
	Collect  CollectCmd  `cmd:"" help:"Run profile test groups, filter relay samples, and merge into one profile."`
	Bench    BenchCmd    `cmd:"" help:"Compile benchmark binaries per PGO variant, run interleaved rounds, and run benchstat."`
	PRBody   PRBodyCmd   `cmd:"" help:"Render the Go PGO refresh pull request body." name:"pr-body"`
	OpenPR   OpenPRCmd   `cmd:"" help:"Commit a validated Go PGO profile via GraphQL, open/update the PR, and arm auto-merge." name:"open-pr"`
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

// ValidateCmd confirms a Go PGO profile is a regular bounded file accepted by `go tool pprof`.
type ValidateCmd struct {
	Profile        string `arg:"" help:"Path to Go PGO profile to validate."`
	GoCmd          string `default:"go" env:"GOCMD" help:"Go executable to invoke." name:"go-cmd"`
	MinBytes       int64  `default:"4096" env:"PGO_PROFILE_MIN_BYTES" help:"Minimum allowed profile size in bytes (0 = no min)." name:"min-bytes"`
	MaxBytes       int64  `default:"2097152" env:"PGO_PROFILE_MAX_BYTES" help:"Maximum allowed profile size in bytes (0 = no max)." name:"max-bytes"`
	RequireSamples bool   `help:"Require pprof output to report at least one sample." name:"require-samples"`
}

// Run checks regular-file/size bounds and runs `go tool pprof -top -nodecount=5`.
func (c *ValidateCmd) Run(rt *runtime.Runtime) error {
	info, err := os.Lstat(c.Profile)
	if err != nil {
		return fmt.Errorf("stat profile %s: %w", c.Profile, err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("profile %s is empty or a directory", c.Profile)
	}
	if c.MinBytes > 0 && info.Size() < c.MinBytes {
		return fmt.Errorf("profile %s is %d bytes, below minimum %d", c.Profile, info.Size(), c.MinBytes)
	}
	if c.MaxBytes > 0 && info.Size() > c.MaxBytes {
		return fmt.Errorf("profile %s is %d bytes, above maximum %d", c.Profile, info.Size(), c.MaxBytes)
	}
	goBin := goOrDefault(c.GoCmd)
	nodeCount := "-nodecount=1"
	if c.RequireSamples {
		nodeCount = "-nodecount=5"
	}
	cmd := proc.Command(rt.Ctx, goBin, "tool", "pprof", "-top", nodeCount, c.Profile)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("validate profile %s via pprof: %w: %s", c.Profile, err, strings.TrimSpace(string(out)))
	}
	if c.RequireSamples && !hasNonZeroSamples(out) {
		return fmt.Errorf("profile %s has no samples", c.Profile)
	}
	_, _ = fmt.Fprintf(rt.Stdout, "valid Go PGO profile: %s (%d bytes)\n", c.Profile, info.Size())
	return nil
}

func hasNonZeroSamples(out []byte) bool {
	m := pgoSamplesRe.FindSubmatch(out)
	if m == nil {
		return false
	}
	v, err := strconv.ParseFloat(string(m[1]), 64)
	return err == nil && v > 0
}

// CheckCmd verifies a Go binary was compiled with `-pgo=...`.
type CheckCmd struct {
	Binary       string `arg:"" help:"Path to built Go binary."`
	ExpectSuffix string `help:"Required suffix for the -pgo= build setting (e.g. /cmd/relayproxy/default.pgo)." name:"expect-suffix"`
	GoCmd        string `default:"go" env:"GOCMD" help:"Go executable to invoke." name:"go-cmd"`
}

// Run inspects `go version -m` output and enforces the `-pgo=` build setting.
func (c *CheckCmd) Run(rt *runtime.Runtime) error {
	goBin := goOrDefault(c.GoCmd)
	out, err := proc.Command(rt.Ctx, goBin, "version", "-m", c.Binary).Output()
	if err != nil {
		return fmt.Errorf("inspect %s via go version -m: %w", c.Binary, err)
	}
	m := pgoSettingRe.FindSubmatch(out)
	if m == nil {
		return fmt.Errorf("%s was not built with a -pgo= profile", c.Binary)
	}
	val := strings.TrimSpace(string(m[1]))
	if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
		if unq, uErr := strconv.Unquote(val); uErr == nil {
			val = unq
		}
	}
	if c.ExpectSuffix != "" && !strings.HasSuffix(val, c.ExpectSuffix) {
		return fmt.Errorf("%s was built with -pgo=%s (expected suffix %s)", c.Binary, val, c.ExpectSuffix)
	}
	_, _ = fmt.Fprintf(rt.Stdout, "\tbuild\t-pgo=%s\n", val)
	return nil
}

// OverlapCmd compares the top N flat functions of two Go PGO profiles concurrently.
type OverlapCmd struct {
	Old        string `arg:"" help:"Path to old profile."`
	New        string `arg:"" help:"Path to new profile."`
	TopN       int    `arg:"" optional:"" default:"30" help:"Number of top flat functions to compare."`
	GoCmd      string `default:"go" env:"GOCMD" help:"Go executable to invoke." name:"go-cmd"`
	JSON       bool   `help:"Write overlap report as JSON." name:"json"`
	Sequential bool   `help:"Run pprof inspections sequentially instead of concurrently." name:"sequential"`
}

type overlapReport struct {
	Common int     `json:"common"`
	Total  int     `json:"total"`
	TopN   int     `json:"top_n"`
	Share  float64 `json:"share"`
}

// Run reads both profiles concurrently with `go tool pprof -top -flat` and reports overlap.
func (c *OverlapCmd) Run(rt *runtime.Runtime) error {
	n := c.TopN
	if n <= 0 {
		n = 30
	}
	goBin := goOrDefault(c.GoCmd)
	var (
		oldNames []string
		newNames []string
		oldErr   error
		newErr   error
		wg       sync.WaitGroup
	)
	if c.Sequential {
		oldNames, oldErr = topFlatNames(rt.Ctx, goBin, c.Old, n)
		if oldErr == nil {
			newNames, newErr = topFlatNames(rt.Ctx, goBin, c.New, n)
		}
	} else {
		wg.Add(2)
		go func() {
			defer wg.Done()
			oldNames, oldErr = topFlatNames(rt.Ctx, goBin, c.Old, n)
		}()
		go func() {
			defer wg.Done()
			newNames, newErr = topFlatNames(rt.Ctx, goBin, c.New, n)
		}()
		wg.Wait()
	}
	if oldErr != nil {
		return oldErr
	}
	if newErr != nil {
		return newErr
	}
	if len(oldNames) < n || len(newNames) < n {
		return fmt.Errorf(
			"fewer than %d functions in a profile (%d vs %d): not comparable",
			n,
			len(oldNames),
			len(newNames),
		)
	}
	newSet := make(map[string]struct{}, len(newNames))
	for _, name := range newNames {
		newSet[name] = struct{}{}
	}
	common := 0
	for _, name := range oldNames {
		if _, ok := newSet[name]; ok {
			common++
		}
	}
	rep := overlapReport{
		Common: common,
		Total:  len(oldNames),
		TopN:   n,
		Share:  float64(common) / float64(len(oldNames)),
	}
	if c.JSON {
		enc := json.NewEncoder(rt.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	_, _ = fmt.Fprintf(rt.Stdout, "overlap %d/%d functions of the top %d\n", rep.Common, rep.Total, rep.TopN)
	_, _ = fmt.Fprintf(rt.Stdout, "share %.2f\n", rep.Share)
	return nil
}

func topFlatNames(ctx context.Context, goBin, profile string, n int) ([]string, error) {
	out, err := proc.Command(ctx, goBin, "tool", "pprof", "-top", "-flat",
		"-nodefraction=0", "-edgefraction=0",
		fmt.Sprintf("-nodecount=%d", n), profile).Output()
	if err != nil {
		return nil, fmt.Errorf("pprof top on %s: %w", profile, err)
	}
	seen := make(map[string]struct{}, n)
	names := make([]string, 0, n)
	inTable := false
	for _, line := range strings.Split(string(out), "\n") {
		if !inTable {
			if pgoFlatHdrRe.MatchString(line) {
				inTable = true
			}
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		name := fields[5]
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}

func goOrDefault(v string) string {
	if v == "" {
		return "go"
	}
	return v
}
