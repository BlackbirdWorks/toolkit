package lint

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/blackbirdworks/toolkit/internal/runtime"
)

var (
	issueCountRe = regexp.MustCompile(`(?m)^([0-9]+) issues?[.:]?$`)
	goflagsPRe   = regexp.MustCompile(`-p=([0-9]+)`)
)

// ChangedCmd resolves changed Go packages and runs batched linters.
type ChangedCmd struct {
	Files        []string      `arg:"" optional:"" help:"Explicit Go files to lint instead of diffing git."`
	Base         string        `default:"origin/main" env:"LINT_BASE" help:"Base git ref for merge-base diff." name:"base"`
	WIP          bool          `help:"Diff only uncommitted changes and HEAD~1." name:"wip"`
	List         bool          `help:"Print resolved package patterns to stdout and exit without linting." name:"list"`
	Only         string        `help:"File containing package patterns to intersect with (for CI shards)." name:"only"`
	BatchSize    int           `default:"15" env:"LINT_BATCH" help:"Maximum packages per linter invocation." name:"batch-size"`
	Timeout      string        `default:"30m" env:"LINT_TIMEOUT" help:"Per-batch linter timeout (Go duration)." name:"timeout"`
	Concurrency  int           `default:"0" env:"LINT_CONCURRENCY" help:"golangci-lint concurrency (0 = GOFLAGS -p or nproc/2)." name:"concurrency"`
	LockRetries  int           `default:"20" env:"LINT_LOCK_RETRIES" help:"Retries when another golangci-lint holds the lock." name:"lock-retries"`
	LockWait     time.Duration `default:"15s" help:"Wait duration between lock retries." name:"lock-wait"`
	ExcludeDirs  []string      `default:"testdata,vendor" help:"Directory path segments to skip." name:"exclude-dirs"`
	FullTrigger  []string      `help:"Files whose changes force printing full-lint notice." name:"full-trigger"`
	Dir          string        `default:"." help:"Repository directory." name:"dir"`
	GolangciLint string        `default:"golangci-lint" env:"GOLANGCI_LINT" help:"Path to golangci-lint binary." name:"golangci-lint"`
}

type runStats struct {
	total        int
	failed       int
	issues       int
	toolFailures int
}

// Run resolves changed packages and optionally runs golangci-lint, go vet, and mulint-vet.
func (c *ChangedCmd) Run(rt *runtime.Runtime) error {
	root, err := gitToplevel(rt, c.Dir)
	if err != nil {
		return err
	}

	logW := rt.Stdout
	if c.List {
		logW = rt.Stderr
	}

	changedFiles, modDirs, mergeBase, err := c.collectInputs(rt, root, logW)
	if err != nil {
		return err
	}

	if mergeBase != "" && len(c.FullTrigger) > 0 {
		if triggered, trigErr := hasTriggerChange(rt, root, mergeBase, c.FullTrigger); trigErr == nil && triggered {
			_, _ = fmt.Fprintf(logW, "lint-changed: trigger file changed vs %s\n", mergeBase)
		}
	}

	if len(changedFiles) == 0 && len(modDirs) == 0 {
		_, _ = fmt.Fprintln(logW, "lint-changed: no changed Go files -- nothing to check.")
		return nil
	}

	patterns := resolvePackagePatterns(root, changedFiles, modDirs, c.ExcludeDirs)
	if c.Only != "" {
		allowed, err := readPatternFile(c.Only)
		if err != nil {
			return err
		}
		var filtered []string
		for _, p := range patterns {
			if allowed[p] {
				filtered = append(filtered, p)
			}
		}
		patterns = filtered
	}

	if len(patterns) == 0 {
		_, _ = fmt.Fprintln(logW, "lint-changed: no matching packages to lint.")
		return nil
	}

	if c.List {
		for _, p := range patterns {
			_, _ = fmt.Fprintln(rt.Stdout, p)
		}
		return nil
	}

	return c.executeLinters(rt, root, patterns, logW)
}

func (c *ChangedCmd) collectInputs(rt *runtime.Runtime, root string, logW io.Writer) ([]string, []string, string, error) {
	if len(c.Files) > 0 {
		return c.Files, nil, "", nil
	}

	mergeBase := c.resolveMergeBase(rt, root)
	fileSet := make(map[string]struct{})
	addLines := func(out []byte) {
		sc := bufio.NewScanner(bytes.NewReader(out))
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line != "" {
				fileSet[filepath.ToSlash(line)] = struct{}{}
			}
		}
	}

	if mergeBase != "" {
		if out, err := gitCmd(rt, root, "diff", "--no-renames", "--name-only", "--diff-filter=ACMR", mergeBase, "--", "*.go"); err == nil {
			addLines(out)
		}
	}
	if out, err := gitCmd(rt, root, "diff", "--no-renames", "--name-only", "--diff-filter=ACMR", "HEAD", "--", "*.go"); err == nil {
		addLines(out)
	}
	if out, err := gitCmd(rt, root, "ls-files", "--others", "--exclude-standard", "--", "*.go"); err == nil {
		addLines(out)
	}

	var modDirs []string
	if mergeBase != "" {
		var err error
		modDirs, err = FindModImpact(rt, root, mergeBase)
		if err != nil {
			_, _ = fmt.Fprintf(logW, "lint-changed: modimpact warning: %v\n", err)
		} else if len(modDirs) > 0 {
			_, _ = fmt.Fprintf(logW, "lint-changed: go.mod changed -- adding %d package(s) importing a changed module\n", len(modDirs))
		}
	}

	files := make([]string, 0, len(fileSet))
	for f := range fileSet {
		files = append(files, f)
	}
	sort.Strings(files)
	return files, modDirs, mergeBase, nil
}

func (c *ChangedCmd) resolveMergeBase(rt *runtime.Runtime, root string) string {
	if c.WIP {
		if _, err := gitCmd(rt, root, "rev-parse", "--verify", "-q", "HEAD~1"); err == nil {
			return "HEAD~1"
		}
		return ""
	}
	if c.Base == "" {
		return ""
	}
	if _, err := gitCmd(rt, root, "rev-parse", "--verify", "-q", c.Base); err != nil {
		return ""
	}
	out, err := gitCmd(rt, root, "merge-base", "HEAD", c.Base)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func hasTriggerChange(rt *runtime.Runtime, root, base string, triggers []string) (bool, error) {
	args := append([]string{"diff", "--name-only", base, "HEAD", "--"}, triggers...)
	out, err := gitCmd(rt, root, args...)
	if err != nil {
		return false, err
	}
	return len(bytes.TrimSpace(out)) > 0, nil
}

func resolvePackagePatterns(root string, files, modDirs, excludeDirs []string) []string {
	exclSet := make(map[string]struct{}, len(excludeDirs))
	for _, d := range excludeDirs {
		d = strings.Trim(strings.TrimSpace(d), "/")
		if d != "" {
			exclSet[d] = struct{}{}
		}
	}

	dirSet := make(map[string]struct{})
	addDir := func(relDir string) {
		relDir = filepath.ToSlash(filepath.Clean(relDir))
		if isExcludedDir(relDir, exclSet) {
			return
		}
		fullDir := filepath.Join(root, filepath.FromSlash(relDir))
		matches, err := filepath.Glob(filepath.Join(fullDir, "*.go"))
		if err != nil || len(matches) == 0 {
			return
		}
		if relDir == "." {
			dirSet["."] = struct{}{}
			return
		}
		dirSet["./"+strings.TrimPrefix(relDir, "./")] = struct{}{}
	}

	for _, f := range files {
		full := filepath.Join(root, filepath.FromSlash(f))
		if _, err := os.Stat(full); err != nil {
			continue
		}
		addDir(filepath.Dir(f))
	}
	for _, d := range modDirs {
		addDir(d)
	}

	patterns := make([]string, 0, len(dirSet))
	for p := range dirSet {
		patterns = append(patterns, p)
	}
	sort.Strings(patterns)
	return patterns
}

func isExcludedDir(relDir string, excl map[string]struct{}) bool {
	if len(excl) == 0 {
		return false
	}
	for _, seg := range strings.Split(relDir, "/") {
		if _, ok := excl[seg]; ok {
			return true
		}
	}
	return false
}

func readPatternFile(path string) (map[string]bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open --only file %s: %w", path, err)
	}
	defer f.Close()
	set := make(map[string]bool)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		p := strings.TrimSpace(sc.Text())
		if p != "" {
			set[p] = true
		}
	}
	return set, sc.Err()
}

func (c *ChangedCmd) executeLinters(rt *runtime.Runtime, root string, patterns []string, logW io.Writer) error {
	timeoutDur, err := time.ParseDuration(c.Timeout)
	if err != nil {
		return fmt.Errorf("parse --timeout %q: %w", c.Timeout, err)
	}
	hardTimeout := timeoutDur + 2*time.Minute
	conc := c.resolveConcurrency(rt)
	batchSize := c.BatchSize
	if batchSize < 1 {
		batchSize = 15
	}

	var stats runStats
	overallOK := true

	glBin := c.GolangciLint
	if glBin == "" {
		glBin = "golangci-lint"
	}
	glArgs := []string{"run", "--timeout", c.Timeout, "--concurrency", strconv.Itoa(conc)}
	if !c.runBatched(rt, root, "golangci-lint", glBin, glArgs, patterns, batchSize, hardTimeout, logW, &stats) {
		overallOK = false
	}
	if !c.runBatched(rt, root, "go vet", "go", []string{"vet"}, patterns, batchSize, hardTimeout, logW, &stats) {
		overallOK = false
	}

	if mulintOut, err := exec.CommandContext(rt.Ctx, "go", "tool", "-n", "mulint-vet").Output(); err == nil {
		mulintBin := strings.TrimSpace(string(mulintOut))
		if mulintBin != "" {
			if !c.runBatched(rt, root, "mulint-vet", "go", []string{"vet", "-vettool=" + mulintBin}, patterns, batchSize, hardTimeout, logW, &stats) {
				overallOK = false
			}
		}
	}

	if !overallOK {
		msg := fmt.Sprintf(
			"lint-changed: SUMMARY: FAILED -- %d issue(s) across %d failing run(s) of %d (%d tool failure(s))",
			stats.issues, stats.failed, stats.total, stats.toolFailures,
		)
		_, _ = fmt.Fprintln(logW, msg)
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
	}

	_, _ = fmt.Fprintf(logW, "lint-changed: SUMMARY: OK -- 0 issues across %d run(s)\n", stats.total)
	return nil
}

func (c *ChangedCmd) resolveConcurrency(rt *runtime.Runtime) int {
	if c.Concurrency > 0 {
		return c.Concurrency
	}
	if goflags, ok := rt.LookupEnv("GOFLAGS"); ok {
		if m := goflagsPRe.FindStringSubmatch(goflags); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
				return n
			}
		}
	}
	n := goruntime.NumCPU() / 2
	if n < 1 {
		return 1
	}
	return n
}

func (c *ChangedCmd) runBatched(
	rt *runtime.Runtime,
	root, desc, bin string,
	baseArgs, patterns []string,
	batchSize int,
	hardTimeout time.Duration,
	logW io.Writer,
	stats *runStats,
) bool {
	ok := true
	totalBatches := (len(patterns) + batchSize - 1) / batchSize
	for i := 0; i < len(patterns); i += batchSize {
		end := min(i+batchSize, len(patterns))
		batch := patterns[i:end]
		batchDesc := fmt.Sprintf("%s batch %d/%d (%s ... %s)", desc, (i/batchSize)+1, totalBatches, batch[0], batch[len(batch)-1])
		args := append(append([]string(nil), baseArgs...), batch...)
		if !c.runOne(rt, root, batchDesc, bin, args, hardTimeout, logW, stats) {
			ok = false
		}
	}
	if ok {
		_, _ = fmt.Fprintf(logW, "lint-changed: %s passed\n", desc)
	} else {
		_, _ = fmt.Fprintf(logW, "lint-changed: %s FAILED\n", desc)
	}
	return ok
}

func (c *ChangedCmd) runOne(
	rt *runtime.Runtime,
	root, desc, bin string,
	args []string,
	hardTimeout time.Duration,
	logW io.Writer,
	stats *runStats,
) bool {
	attempt := 0
	for {
		ctx, cancel := context.WithTimeout(rt.Ctx, hardTimeout)
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = root
		var outBuf bytes.Buffer
		mw := io.MultiWriter(logW, &outBuf)
		cmd.Stdout = mw
		cmd.Stderr = mw
		err := cmd.Run()
		timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
		cancel()

		outStr := outBuf.String()
		if err != nil && strings.Contains(outStr, "parallel golangci-lint is running") && attempt < c.LockRetries {
			attempt++
			waitDur := c.LockWait
			if waitDur <= 0 {
				waitDur = 15 * time.Second
			}
			_, _ = fmt.Fprintf(logW, "lint-changed: another golangci-lint holds the lock; retry %d/%d in %s\n", attempt, c.LockRetries, waitDur)
			select {
			case <-time.After(waitDur):
				continue
			case <-rt.Ctx.Done():
				err = rt.Ctx.Err()
			}
		}

		stats.total++
		if timedOut || strings.Contains(outStr, "context deadline exceeded") {
			_, _ = fmt.Fprintf(logW, "lint-changed: TIMEOUT (LINT_TIMEOUT=%s) in %s\n", c.Timeout, desc)
		}
		if err != nil {
			stats.failed++
			matches := issueCountRe.FindAllStringSubmatch(outStr, -1)
			issueCount := 0
			if len(matches) > 0 {
				issueCount, _ = strconv.Atoi(matches[len(matches)-1][1])
			}
			stats.issues += issueCount
			if issueCount == 0 {
				stats.toolFailures++
				_, _ = fmt.Fprintf(logW, "lint-changed: %s exited with error and reported no findings -- tool failure, NOT a clean run\n", desc)
			}
			return false
		}
		return true
	}
}

func gitCmd(rt *runtime.Runtime, root string, args ...string) ([]byte, error) {
	fullArgs := append([]string{"-C", root}, args...)
	cmd := exec.CommandContext(rt.Ctx, "git", fullArgs...)
	return cmd.Output()
}
