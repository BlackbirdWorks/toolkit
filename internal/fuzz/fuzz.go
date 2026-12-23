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
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// Cmd groups fuzz discovery and execution subcommands.
type Cmd struct {
	List ListCmd `cmd:"" help:"Discover Go or Rust fuzz targets and emit text or GitHub Actions matrix JSON."`
	Run  RunCmd  `cmd:"" help:"Run Go or Rust fuzz targets for a bounded duration." name:"run"`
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
	Lang        string `default:"auto" enum:"auto,go,rust" help:"Project language: auto, go, or rust." name:"lang"`
	Module      string `default:"." help:"Go module directory (for Go)." name:"module"`
	TargetDir   string `help:"Go package directory relative to module (e.g. ./internal/cache)." name:"target-dir"`
	FuzzTime    string `default:"10s" env:"FUZZTIME" help:"Go fuzz duration (e.g. 10s)." name:"fuzztime"`
	GoCmd       string `default:"go" env:"GOCMD" help:"Go executable to invoke (for Go)." name:"go-cmd"`
	Target      string `help:"Rust fuzz target name (empty = run all targets)." name:"target"`
	Seconds     int    `default:"10" help:"Rust fuzz duration in seconds." name:"seconds"`
	MaxLen      int    `default:"4096" env:"FUZZ_MAX_LEN" help:"Rust libFuzzer max_len." name:"max-len"`
	ItemTimeout int    `default:"10" env:"FUZZ_ITEM_TIMEOUT" help:"Rust libFuzzer timeout per input (seconds)." name:"item-timeout"`
	FuzzDir     string `default:"fuzz" help:"Rust cargo-fuzz directory." name:"fuzz-dir"`
	CargoFuzz   string `default:"cargo-fuzz" env:"CARGO_FUZZ" help:"Path to cargo-fuzz binary." name:"cargo-fuzz"`
	Rustc       string `default:"rustc" env:"RUSTC" help:"Path to rustc binary." name:"rustc"`
	Triple      string `env:"FUZZ_TARGET_TRIPLE" help:"Rust target triple (default: rustc host)." name:"triple"`
	Dir         string `default:"." help:"Repository root directory." name:"dir"`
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
	listCmd := exec.CommandContext(rt.Ctx, goCmd, "test", pkgDir, "-list", "^Fuzz")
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
	for _, name := range names {
		_, _ = fmt.Fprintf(rt.Stdout, "-> %s %s %s (%s)\n", modLabel, pkgDir, name, fuzzTime)
		runCmd := exec.CommandContext(rt.Ctx, goCmd, "test", "-run=^$", "-fuzz=^"+name+"$", "-fuzztime="+fuzzTime, pkgDir)
		runCmd.Dir = modDir
		runCmd.Stdout = rt.Stdout
		runCmd.Stderr = rt.Stderr
		if err := runCmd.Run(); err != nil {
			return fmt.Errorf("fuzz %s %s %s failed: %w", modLabel, pkgDir, name, err)
		}
	}
	return nil
}

func (c *RunCmd) runRust(rt *runtime.Runtime, fuzzDir string) error {
	if c.Seconds < 1 {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: errors.New("--seconds must be >= 1")}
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

	triple := c.Triple
	if triple == "" {
		rustcBin := c.Rustc
		if rustcBin == "" {
			rustcBin = "rustc"
		}
		rustcCmd := exec.CommandContext(rt.Ctx, rustcBin, "-vV")
		rustcCmd.Env = append(os.Environ(), "RUSTUP_TOOLCHAIN=nightly")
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
		if err := c.runRustTarget(rt, fuzzDir, name, triple); err != nil {
			return err
		}
	}
	return nil
}

func (c *RunCmd) runRustTarget(rt *runtime.Runtime, fuzzDir, name, triple string) error {
	tmpCorpus, err := os.MkdirTemp("", "toolkit-fuzz-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpCorpus)

	args := []string{"run", "--fuzz-dir", fuzzDir, "--target", triple, name, tmpCorpus}
	seedDir := filepath.Join(c.Dir, fuzzDir, "corpus", name)
	if info, err := os.Stat(seedDir); err == nil && info.IsDir() {
		args = append(args, seedDir)
	}
	args = append(args,
		"--",
		fmt.Sprintf("-max_total_time=%d", c.Seconds),
		fmt.Sprintf("-max_len=%d", c.MaxLen),
		fmt.Sprintf("-timeout=%d", c.ItemTimeout),
	)

	cargoFuzz := c.CargoFuzz
	if cargoFuzz == "" {
		cargoFuzz = "cargo-fuzz"
	}
	_, _ = fmt.Fprintf(rt.Stdout, "-> fuzzing %s for %ds\n", name, c.Seconds)
	cmd := exec.CommandContext(rt.Ctx, cargoFuzz, args...)
	cmd.Dir = c.Dir
	cmd.Env = append(os.Environ(), "RUSTUP_TOOLCHAIN=nightly")
	cmd.Stdout = rt.Stdout
	cmd.Stderr = rt.Stderr
	return cmd.Run()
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
