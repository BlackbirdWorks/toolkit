package shard

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"sort"
	"strings"
	"sync"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// maxConcurrentReads bounds the test files open at once, so that a low descriptor limit is not exhausted.
const maxConcurrentReads = 8

// TestsCmd discovers top-level Test* functions via Go AST and emits a round-robin -run regex.
type TestsCmd struct {
	Paths        []string `help:"Directories (optionally ending in /...) to scan for *_test.go files." name:"paths" required:""`
	Index        int      `default:"0" help:"0-based shard index." name:"index"`
	Total        int      `default:"1" help:"Total number of shards." name:"total"`
	Check        bool     `help:"Verify discovered tests partition cleanly across shards." name:"check"`
	Tags         string   `help:"Comma-separated build tags for evaluating //go:build constraints." name:"tags"`
	ExcludeRegex string   `help:"Optional regex of test names to exclude." name:"exclude-regex"`
	Dir          string   `default:"." help:"Base directory for relative paths." name:"dir"`
}

// Run executes test function sharding.
func (c *TestsCmd) Run(rt *runtime.Runtime) error {
	if c.Total < 1 {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: errors.New("--total must be >= 1")}
	}
	if !c.Check && (c.Index < 0 || c.Index >= c.Total) {
		return &runtime.ExitError{
			Code: runtime.ExitUsage,
			Err:  fmt.Errorf("--index %d out of range 0..%d", c.Index, c.Total-1),
		}
	}

	var exclRe *regexp.Regexp
	if c.ExcludeRegex != "" {
		var err error
		exclRe, err = regexp.Compile(c.ExcludeRegex)
		if err != nil {
			return fmt.Errorf("compile --exclude-regex: %w", err)
		}
	}

	tagSet := parseTagSet(c.Tags)
	tests, err := discoverTests(c.Dir, c.Paths, tagSet, exclRe)
	if err != nil {
		return err
	}

	if c.Check {
		counts := make([]int, c.Total)
		for i := range tests {
			counts[i%c.Total]++
		}
		for i, n := range counts {
			_, _ = fmt.Fprintf(rt.Stdout, "shard %d: %d tests\n", i, n)
		}
		_, _ = fmt.Fprintf(rt.Stdout, "OK: %d tests across %d shards\n", len(tests), c.Total)
		return nil
	}

	var selected []string
	for i, name := range tests {
		if i%c.Total == c.Index {
			selected = append(selected, name)
		}
	}
	pattern := "^$"
	if len(selected) > 0 {
		pattern = "^(" + strings.Join(selected, "|") + ")$"
	}
	_, _ = fmt.Fprintln(rt.Stdout, pattern)
	if len(selected) == 0 {
		gha.WarningAnnotation(rt.Stderr, fmt.Sprintf("shard %d of %d has no selected tests", c.Index, c.Total))
	}
	return gha.WriteOutputs(rt.OutputPath(), map[string]string{
		"pattern": pattern,
		"count":   fmt.Sprintf("%d", len(selected)),
	})
}

func parseTagSet(tags string) map[string]bool {
	set := make(map[string]bool)
	for _, t := range strings.Split(tags, ",") {
		t = strings.TrimSpace(t)
		if t != "" {
			set[t] = true
		}
	}
	return set
}

func discoverTests(baseDir string, rawPaths []string, tagSet map[string]bool, exclRe *regexp.Regexp) ([]string, error) {
	var files []string
	for _, raw := range rawPaths {
		recursive := strings.HasSuffix(raw, "/...")
		target := strings.TrimSuffix(raw, "/...")
		if !filepath.IsAbs(target) {
			target = filepath.Join(baseDir, filepath.FromSlash(target))
		}
		collected, err := collectTestFiles(target, recursive)
		if err != nil {
			return nil, err
		}
		files = append(files, collected...)
	}

	type fileResult struct {
		names []string
		err   error
	}
	results := make([]fileResult, len(files))
	parseOne := func(i int) {
		fset := token.NewFileSet()
		names, err := parseTestFileNames(fset, files[i], tagSet, exclRe)
		results[i] = fileResult{names: names, err: err}
	}
	if len(files) <= 1 {
		for i := range files {
			parseOne(i)
		}
	} else {
		workers := min(len(files), maxConcurrentReads, max(1, goruntime.GOMAXPROCS(0)))
		jobs := make(chan int, len(files))
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				for i := range jobs {
					parseOne(i)
				}
			}()
		}
		for i := range files {
			jobs <- i
		}
		close(jobs)
		wg.Wait()
	}

	seen := make(map[string]struct{}, len(files)*2)
	for _, r := range results {
		if r.err != nil {
			return nil, r.err
		}
		for _, name := range r.names {
			seen[name] = struct{}{}
		}
	}

	tests := make([]string, 0, len(seen))
	for name := range seen {
		tests = append(tests, name)
	}
	sort.Strings(tests)
	return tests, nil
}

func collectTestFiles(target string, recursive bool) ([]string, error) {
	if !recursive {
		entries, err := os.ReadDir(target)
		if err != nil {
			return nil, fmt.Errorf("read test dir %s: %w", target, err)
		}
		var out []string
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			out = append(out, filepath.Join(target, e.Name()))
		}
		return out, nil
	}

	var out []string
	err := filepath.WalkDir(target, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "vendor", "testdata", "node_modules":
				if p != target {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		out = append(out, p)
		return nil
	})
	return out, err
}

func parseTestFileNames(
	fset *token.FileSet,
	filePath string,
	tagSet map[string]bool,
	exclRe *regexp.Regexp,
) ([]string, error) {
	src, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", filePath, err)
	}
	if !matchesBuildTags(src, tagSet) {
		return nil, nil
	}
	file, err := parser.ParseFile(fset, filePath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", filePath, err)
	}
	var names []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		name := fn.Name.Name
		if name == "TestMain" || !strings.HasPrefix(name, "Test") {
			continue
		}
		if !isTestingTFunc(fn.Type) {
			continue
		}
		if exclRe != nil && exclRe.MatchString(name) {
			continue
		}
		names = append(names, name)
	}
	return names, nil
}

func matchesBuildTags(src []byte, tagSet map[string]bool) bool {
	rest := src
	for len(rest) > 0 {
		line, after, hasNL := bytes.Cut(rest, []byte{'\n'})
		rest = after
		trimmed := strings.TrimSpace(string(line))
		if strings.HasPrefix(trimmed, "package ") {
			break
		}
		if strings.HasPrefix(trimmed, "//go:build ") || strings.HasPrefix(trimmed, "// +build ") {
			expr, err := constraint.Parse(trimmed)
			if err != nil {
				return true
			}
			if len(tagSet) == 0 {
				return expr.Eval(func(string) bool { return false })
			}
			return expr.Eval(func(tag string) bool { return tagSet[tag] })
		}
		if !hasNL {
			break
		}
	}
	return true
}

func isTestingTFunc(ft *ast.FuncType) bool {
	if ft.Params == nil || len(ft.Params.List) != 1 {
		return false
	}
	param := ft.Params.List[0]
	if len(param.Names) > 1 {
		return false
	}
	star, ok := param.Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	return sel.Sel.Name == "T"
}
