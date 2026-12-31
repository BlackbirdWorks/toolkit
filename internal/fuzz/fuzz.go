// Package fuzz discovers and runs Go and Rust fuzz targets.
package fuzz

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// Cmd groups fuzz discovery and execution subcommands.
type Cmd struct {
	List   ListCmd   `cmd:"" help:"Discover Go or Rust fuzz targets and emit text or GitHub Actions matrix JSON."`
	Run    RunCmd    `cmd:"" help:"Run Go or Rust fuzz targets for a bounded duration." name:"run"`
	Corpus CorpusCmd `cmd:"" help:"Manage persisted Rust fuzz corpora."`
}

// ListCmd discovers Go or Rust fuzz targets.
type ListCmd struct {
	Lang    string   `default:"auto" enum:"auto,go,rust" help:"Project language: auto, go, or rust." name:"lang"`
	Modules []string `help:"Go module directories to scan (default: auto-discover go.mod files)." name:"modules"`
	FuzzDir string   `default:"fuzz" help:"Rust cargo-fuzz directory." name:"fuzz-dir"`
	Format  string   `default:"text" enum:"text,matrix" help:"Output format: text or matrix JSON." name:"format"`
	Dir     string   `default:"." help:"Repository root directory." name:"dir"`
}

// RunCmd executes Go or Rust fuzz targets.
type RunCmd struct {
	Lang         string `default:"auto" enum:"auto,go,rust" help:"Project language: auto, go, or rust." name:"lang"`
	Module       string `default:"." help:"Go module directory (for Go)." name:"module"`
	TargetDir    string `help:"Go package directory relative to module (e.g. ./internal/cache)." name:"target-dir"`
	FuzzTime     string `default:"10s" env:"FUZZTIME" help:"Go fuzz duration (e.g. 10s)." name:"fuzztime"`
	GoCmd        string `default:"go" env:"GOCMD" help:"Go executable to invoke (for Go)." name:"go-cmd"`
	Target       string `help:"Rust fuzz target name (empty = run all targets)." name:"target"`
	Config       string `help:"Optional YAML config with defaults and per-target max_len/seconds." name:"config"`
	Seconds      string `help:"Rust fuzz duration (e.g. 30s, 5m, or integer seconds; empty uses config/default)." name:"seconds"`
	MinSeconds   string `help:"Optional minimum duration bound (e.g. 10s)." name:"min-seconds"`
	MaxSeconds   string `help:"Optional maximum duration bound (e.g. 30m)." name:"max-seconds"`
	MaxLen       int    `env:"FUZZ_MAX_LEN" help:"Rust libFuzzer max_len (0 uses config/default 4096)." name:"max-len"`
	ItemTimeout  int    `default:"10" env:"FUZZ_ITEM_TIMEOUT" help:"Rust libFuzzer timeout per input (seconds)." name:"item-timeout"`
	KeepDir      string `help:"Persistent directory holding <keep-dir>/<target> corpora." name:"keep-dir"`
	Minimise     bool   `env:"MINIMISE" help:"Merge (-merge=1) and size-bound kept corpus after fuzzing." name:"minimise"`
	MaxKeptBytes string `default:"8MiB" help:"Maximum total bytes kept per target when --minimise is set." name:"max-kept-bytes"`
	FuzzDir      string `default:"fuzz" help:"Rust cargo-fuzz directory." name:"fuzz-dir"`
	CargoFuzz    string `default:"cargo-fuzz" env:"CARGO_FUZZ" help:"Path to cargo-fuzz binary." name:"cargo-fuzz"`
	Rustc        string `default:"rustc" env:"RUSTC" help:"Path to rustc binary." name:"rustc"`
	Triple       string `env:"FUZZ_TARGET_TRIPLE" help:"Rust target triple (default: rustc host)." name:"triple"`
	Dir          string `default:"." help:"Repository root directory." name:"dir"`
}

// GoFuzzDir identifies one Go module and package dir containing Fuzz* functions.
type GoFuzzDir struct {
	Module string `json:"module"`
	Dir    string `json:"dir"`
}

// Run discovers fuzz targets.
func (c *ListCmd) Run(rt *runtime.Runtime) error {
	fuzzDir := c.FuzzDir
	if fuzzDir == "" {
		fuzzDir = "fuzz"
	}
	lang, err := detectLang(c.Dir, c.Lang, fuzzDir)
	if err != nil {
		return err
	}

	var matrixJSON string
	var count int
	switch lang {
	case "go":
		dirs, err := DiscoverGoFuzz(c.Dir, c.Modules)
		if err != nil {
			return err
		}
		count = len(dirs)
		payload := struct {
			Include []GoFuzzDir `json:"include"`
		}{Include: dirs}
		if payload.Include == nil {
			payload.Include = []GoFuzzDir{}
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		matrixJSON = string(raw)
		if c.Format == "matrix" {
			_, _ = fmt.Fprintln(rt.Stdout, matrixJSON)
		} else {
			for _, d := range dirs {
				_, _ = fmt.Fprintf(rt.Stdout, "%s %s\n", d.Module, d.Dir)
			}
		}
	case "rust":
		targets, err := DiscoverRustFuzz(c.Dir, fuzzDir)
		if err != nil {
			return err
		}
		count = len(targets)
		type rustEntry struct {
			Target string `json:"target"`
		}
		entries := make([]rustEntry, 0, len(targets))
		for _, t := range targets {
			entries = append(entries, rustEntry{Target: t})
		}
		raw, err := json.Marshal(struct {
			Include []rustEntry `json:"include"`
		}{Include: entries})
		if err != nil {
			return err
		}
		matrixJSON = string(raw)
		if c.Format == "matrix" {
			_, _ = fmt.Fprintln(rt.Stdout, matrixJSON)
		} else {
			for _, t := range targets {
				_, _ = fmt.Fprintln(rt.Stdout, t)
			}
		}
	}

	return gha.WriteOutputs(rt.OutputPath(), map[string]string{
		"matrix": matrixJSON,
		"count":  fmt.Sprintf("%d", count),
	})
}

// Run executes fuzz targets.
func (c *RunCmd) Run(rt *runtime.Runtime) error {
	fuzzDir := c.FuzzDir
	if fuzzDir == "" {
		fuzzDir = "fuzz"
	}
	lang, err := detectLang(c.Dir, c.Lang, fuzzDir)
	if err != nil {
		return err
	}
	if lang == "rust" {
		return c.runRust(rt, fuzzDir)
	}
	return c.runGo(rt)
}

func (c *RunCmd) runGo(rt *runtime.Runtime) error {
	goCmd := c.GoCmd
	if goCmd == "" {
		goCmd = "go"
	}
	if c.TargetDir != "" {
		modDir := filepath.Join(c.Dir, filepath.FromSlash(c.Module))
		return runGoFuzzDir(rt, goCmd, modDir, c.Module, c.TargetDir, c.FuzzTime)
	}
	dirs, err := DiscoverGoFuzz(c.Dir, nil)
	if err != nil {
		return err
	}
	if len(dirs) == 0 {
		return errors.New("no Go fuzz targets found")
	}
	for _, d := range dirs {
		modDir := filepath.Join(c.Dir, filepath.FromSlash(d.Module))
		if err := runGoFuzzDir(rt, goCmd, modDir, d.Module, d.Dir, c.FuzzTime); err != nil {
			return err
		}
	}
	return nil
}

func runGoFuzzDir(rt *runtime.Runtime, goCmd, modDir, modLabel, pkgDir, fuzzTime string) error {
	listCmd := proc.Command(rt.Ctx, goCmd, "test", pkgDir, "-list", "^Fuzz")
	listCmd.Dir = modDir
	out, err := listCmd.Output()
	if err != nil {
		return fmt.Errorf("list fuzz targets in %s %s: %w", modLabel, pkgDir, err)
	}
	var names []string
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "Fuzz") {
			names = append(names, line)
		}
	}
	var errs []error
	for _, name := range names {
		if rt.Ctx.Err() != nil {
			errs = append(errs, rt.Ctx.Err())
			break
		}
		_, _ = fmt.Fprintf(rt.Stdout, "-> %s %s %s (%s)\n", modLabel, pkgDir, name, fuzzTime)
		runCmd := proc.Command(rt.Ctx, goCmd, "test", "-run=^$", "-fuzz=^"+name+"$", "-fuzztime="+fuzzTime, pkgDir)
		runCmd.Dir = modDir
		runCmd.Stdout = rt.Stdout
		runCmd.Stderr = rt.Stderr
		if err := runCmd.Run(); err != nil {
			errs = append(errs, fmt.Errorf("fuzz %s %s %s failed: %w", modLabel, pkgDir, name, err))
		}
	}
	return errors.Join(errs...)
}

func rustToolchainEnv(lookup gha.LookupFunc) []string {
	env := os.Environ()
	if val := gha.Lookup(lookup, "RUSTUP_TOOLCHAIN"); val != "" {
		return replaceOrAppendEnv(env, "RUSTUP_TOOLCHAIN", val)
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "RUSTUP_TOOLCHAIN=") && len(kv) > len("RUSTUP_TOOLCHAIN=") {
			return env
		}
	}
	return replaceOrAppendEnv(env, "RUSTUP_TOOLCHAIN", "nightly")
}

func replaceOrAppendEnv(env []string, key, val string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			continue
		}
		out = append(out, kv)
	}
	return append(out, prefix+val)
}

func (c *RunCmd) runRust(rt *runtime.Runtime, fuzzDir string) error {
	hasBounds := c.MinSeconds != "" || c.MaxSeconds != ""
	cliSeconds := 0
	if strings.TrimSpace(c.Seconds) != "" {
		var err error
		cliSeconds, err = parseDurationSeconds(c.Seconds, hasBounds)
		if err != nil {
			return &runtime.ExitError{Code: runtime.ExitUsage, Err: err}
		}
		if cliSeconds < 1 {
			return &runtime.ExitError{Code: runtime.ExitUsage, Err: errors.New("--seconds must be >= 1")}
		}
		if c.MinSeconds != "" {
			minSec, mErr := parseDurationSeconds(c.MinSeconds, false)
			if mErr != nil {
				return &runtime.ExitError{Code: runtime.ExitUsage, Err: mErr}
			}
			if cliSeconds < minSec {
				return &runtime.ExitError{Code: runtime.ExitUsage, Err: fmt.Errorf("--seconds %ds is below --min-seconds %ds", cliSeconds, minSec)}
			}
		}
		if c.MaxSeconds != "" {
			maxSec, mErr := parseDurationSeconds(c.MaxSeconds, false)
			if mErr != nil {
				return &runtime.ExitError{Code: runtime.ExitUsage, Err: mErr}
			}
			if cliSeconds > maxSec {
				return &runtime.ExitError{Code: runtime.ExitUsage, Err: fmt.Errorf("--seconds %ds exceeds --max-seconds %ds", cliSeconds, maxSec)}
			}
		}
	}

	cfg, err := loadFuzzConfig(c.Config)
	if err != nil {
		return err
	}
	maxKeptBytes, err := parseByteSize(c.MaxKeptBytes)
	if err != nil {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: err}
	}

	targets, err := DiscoverRustFuzz(c.Dir, fuzzDir)
	if err != nil {
		return err
	}
	if c.Target != "" {
		found := false
		for _, t := range targets {
			if t == c.Target {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("unknown fuzz target %q", c.Target)
		}
		targets = []string{c.Target}
	}
	if len(targets) == 0 {
		return errors.New("no Rust fuzz targets found")
	}

	tcEnv := rustToolchainEnv(rt.LookupEnv)
	triple := c.Triple
	if triple == "" {
		rustcBin := c.Rustc
		if rustcBin == "" {
			rustcBin = "rustc"
		}
		rustcCmd := proc.Command(rt.Ctx, rustcBin, "-vV")
		rustcCmd.Env = tcEnv
		out, err := rustcCmd.Output()
		if err != nil {
			return fmt.Errorf("detect rust host triple: %w", err)
		}
		sc := bufio.NewScanner(bytes.NewReader(out))
		for sc.Scan() {
			if rest, ok := strings.CutPrefix(sc.Text(), "host: "); ok {
				triple = strings.TrimSpace(rest)
				break
			}
		}
		if triple == "" {
			return errors.New("could not determine rust host triple")
		}
	}

	for _, name := range targets {
		if err := c.runRustTarget(rt, fuzzDir, name, triple, cliSeconds, cfg, maxKeptBytes, tcEnv); err != nil {
			return err
		}
	}
	return nil
}

func (c *RunCmd) runRustTarget(
	rt *runtime.Runtime,
	fuzzDir, name, triple string,
	cliSeconds int,
	cfg fuzzConfig,
	maxKeptBytes int64,
	tcEnv []string,
) error {
	seconds := 10
	maxLen := 4096
	if cfg.Defaults.Seconds > 0 {
		seconds = cfg.Defaults.Seconds
	}
	if cfg.Defaults.MaxLen > 0 {
		maxLen = cfg.Defaults.MaxLen
	}
	if entry, ok := cfg.Targets[name]; ok {
		if entry.Seconds > 0 {
			seconds = entry.Seconds
		}
		if entry.MaxLen > 0 {
			maxLen = entry.MaxLen
		}
	}
	if cliSeconds > 0 {
		seconds = cliSeconds
	}
	if c.MaxLen > 0 {
		maxLen = c.MaxLen
	}
	itemTimeout := c.ItemTimeout
	if itemTimeout <= 0 {
		itemTimeout = 10
	}

	var corpusDir string
	if c.KeepDir != "" {
		corpusDir = filepath.Join(c.KeepDir, name)
		if err := os.MkdirAll(corpusDir, 0o755); err != nil {
			return fmt.Errorf("create keep dir %s: %w", corpusDir, err)
		}
	} else {
		tmpCorpus, err := os.MkdirTemp("", "toolkit-fuzz-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmpCorpus)
		corpusDir = tmpCorpus
	}

	args := []string{"run", "--fuzz-dir", fuzzDir, "--target", triple, name, corpusDir}
	seedDir := filepath.Join(c.Dir, fuzzDir, "corpus", name)
	if info, err := os.Stat(seedDir); err == nil && info.IsDir() {
		args = append(args, seedDir)
	}
	args = append(args,
		"--",
		fmt.Sprintf("-max_total_time=%d", seconds),
		fmt.Sprintf("-max_len=%d", maxLen),
		fmt.Sprintf("-timeout=%d", itemTimeout),
	)
	dictPath := filepath.Join(c.Dir, fuzzDir, "dict", name+".dict")
	if info, err := os.Stat(dictPath); err == nil && !info.IsDir() {
		if absDict, aErr := filepath.Abs(dictPath); aErr == nil {
			dictPath = absDict
		}
		args = append(args, "-dict="+dictPath)
	}

	cargoFuzz := c.CargoFuzz
	if cargoFuzz == "" {
		cargoFuzz = "cargo-fuzz"
	}
	_, _ = fmt.Fprintf(rt.Stdout, "-> fuzzing %s for %ds (max_len %d)\n", name, seconds, maxLen)
	cmd := proc.Command(rt.Ctx, cargoFuzz, args...)
	cmd.Dir = c.Dir
	cmd.Env = tcEnv
	cmd.Stdout = rt.Stdout
	cmd.Stderr = rt.Stderr
	runErr := cmd.Run()

	if c.Minimise && c.KeepDir != "" {
		mergedDir, mErr := os.MkdirTemp("", "toolkit-fuzz-merge-*")
		if mErr == nil {
			mergeArgs := []string{
				"run", "--fuzz-dir", fuzzDir, "--target", triple, name, mergedDir, corpusDir,
				"--", "-merge=1", fmt.Sprintf("-max_len=%d", maxLen), fmt.Sprintf("-timeout=%d", itemTimeout),
			}
			mCmd := proc.Command(rt.Ctx, cargoFuzz, mergeArgs...)
			mCmd.Dir = c.Dir
			mCmd.Env = tcEnv
			mCmd.Stdout = rt.Stdout
			mCmd.Stderr = rt.Stderr
			if err := mCmd.Run(); err != nil {
				if runErr == nil {
					runErr = err
				}
			} else if kErr := keepMerged(rt, mergedDir, corpusDir, name, maxKeptBytes); kErr != nil && runErr == nil {
				runErr = kErr
			}
			_ = os.RemoveAll(mergedDir)
		} else if runErr == nil {
			runErr = mErr
		}
	}
	return runErr
}

// keepMerged swaps the merged corpus in for the kept one. The old corpus stays until the new one is
// staged, bounded and moved into place.
func keepMerged(rt *runtime.Runtime, mergedDir, corpusDir, name string, maxKeptBytes int64) error {
	stage, err := os.MkdirTemp(filepath.Dir(corpusDir), ".toolkit-fuzz-stage-*")
	if err != nil {
		return fmt.Errorf("replace kept corpus of %s: stage: %w", name, err)
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if cErr := copyTree(mergedDir, stage); cErr != nil {
		return fmt.Errorf("replace kept corpus of %s: copy: %w", name, cErr)
	}
	kept, total, err := pruneCorpusDir(stage, maxKeptBytes)
	if err != nil {
		return fmt.Errorf("bound kept corpus of %s: %w", name, err)
	}
	if sErr := swapDir(stage, corpusDir); sErr != nil {
		return fmt.Errorf("replace kept corpus of %s: swap: %w", name, sErr)
	}
	_, _ = fmt.Fprintf(rt.Stdout, "-> kept %d inputs of %s, %d bytes\n", kept, name, total)
	return nil
}

func detectLang(dir, requested, fuzzDir string) (string, error) {
	if requested != "auto" {
		return requested, nil
	}
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
		return "go", nil
	}
	if _, err := os.Stat(filepath.Join(dir, fuzzDir, "fuzz_targets")); err == nil {
		return "rust", nil
	}
	if _, err := os.Stat(filepath.Join(dir, "Cargo.toml")); err == nil {
		return "rust", nil
	}
	return "", errors.New("could not auto-detect language; pass --lang go or --lang rust")
}

// DiscoverGoFuzz locates directories containing top-level Fuzz* functions across
// the requested or auto-discovered Go modules, skipping nested modules.
func DiscoverGoFuzz(root string, modules []string) ([]GoFuzzDir, error) {
	modList := modules
	if len(modList) == 0 {
		var err error
		modList, err = discoverGoModules(root)
		if err != nil {
			return nil, err
		}
	}

	var out []GoFuzzDir
	for _, mod := range modList {
		modAbs := filepath.Join(root, filepath.FromSlash(mod))
		dirs, err := discoverModuleFuzzDirs(modAbs)
		if err != nil {
			return nil, err
		}
		for _, d := range dirs {
			out = append(out, GoFuzzDir{Module: mod, Dir: d})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Module != out[j].Module {
			return out[i].Module < out[j].Module
		}
		return out[i].Dir < out[j].Dir
	})
	return out, nil
}

func discoverGoModules(root string) ([]string, error) {
	var mods []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "testdata", "vendor":
				if p != root {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if d.Name() != "go.mod" {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(p))
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." || rel == "" {
			mods = append(mods, "./")
		} else {
			mods = append(mods, strings.TrimSuffix(rel, "/")+"/")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(mods)
	return mods, nil
}

func discoverModuleFuzzDirs(modAbs string) ([]string, error) {
	fset := token.NewFileSet()
	dirSet := make(map[string]struct{})
	err := filepath.WalkDir(modAbs, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.IsDir() {
			if p != modAbs {
				switch d.Name() {
				case ".git", "vendor", "node_modules":
					return filepath.SkipDir
				}
				if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		hasFuzz, err := fileHasFuzzFunc(fset, p)
		if err != nil || !hasFuzz {
			return nil
		}
		rel, err := filepath.Rel(modAbs, filepath.Dir(p))
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." || rel == "" {
			dirSet["."] = struct{}{}
		} else {
			dirSet["./"+rel] = struct{}{}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	dirs := make([]string, 0, len(dirSet))
	for d := range dirSet {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	return dirs, nil
}

func fileHasFuzzFunc(fset *token.FileSet, path string) (bool, error) {
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return false, err
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		if strings.HasPrefix(fn.Name.Name, "Fuzz") && isTestingFFunc(fn.Type) {
			return true, nil
		}
	}
	return false, nil
}

func isTestingFFunc(ft *ast.FuncType) bool {
	if ft.Params == nil || len(ft.Params.List) != 1 {
		return false
	}
	star, ok := ft.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	return sel.Sel.Name == "F"
}

// DiscoverRustFuzz lists sorted target names from <dir>/<fuzzDir>/fuzz_targets/*.rs.
func DiscoverRustFuzz(root, fuzzDir string) ([]string, error) {
	targetsDir := filepath.Join(root, filepath.FromSlash(fuzzDir), "fuzz_targets")
	entries, err := os.ReadDir(targetsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", targetsDir, err)
	}
	var targets []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".rs") {
			continue
		}
		targets = append(targets, strings.TrimSuffix(e.Name(), ".rs"))
	}
	sort.Strings(targets)
	return targets, nil
}
