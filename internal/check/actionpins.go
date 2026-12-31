package check

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// ActionPinsCmd ensures GitHub Actions `uses:` references are pinned to full commit SHAs.
type ActionPinsCmd struct {
	Paths  []string `arg:"" optional:"" help:"Files or directories to scan (default: .github)."`
	Repos  []string `help:"Owner/repo filter (repeatable; empty = check all non-local uses references)." name:"repo"`
	Length int      `default:"40" enum:"40,64" help:"Required commit SHA hex length (40 or 64)." name:"length"`
}

// Run scans YAML workflow/action files and reports every unpinned reference.
func (c *ActionPinsCmd) Run(rt *runtime.Runtime) error {
	paths := c.Paths
	if len(paths) == 0 {
		paths = []string{".github"}
	}
	if c.Length != 40 && c.Length != 64 {
		return &runtime.ExitError{
			Code: runtime.ExitUsage,
			Err:  fmt.Errorf("--length must be 40 or 64 (got %d)", c.Length),
		}
	}

	var files []string
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return fmt.Errorf("stat %s: %w", p, err)
		}
		if !info.IsDir() {
			files = append(files, p)
			continue
		}
		walkErr := filepath.WalkDir(p, func(fp string, d fs.DirEntry, wErr error) error {
			if wErr != nil || d.IsDir() {
				return wErr
			}
			lower := strings.ToLower(d.Name())
			if strings.HasSuffix(lower, ".yml") || strings.HasSuffix(lower, ".yaml") {
				files = append(files, fp)
			}
			return nil
		})
		if walkErr != nil {
			return walkErr
		}
	}

	lowerRepos := make([]string, 0, len(c.Repos))
	for _, r := range c.Repos {
		r = strings.ToLower(strings.Trim(strings.TrimSpace(r), "/"))
		if r != "" {
			lowerRepos = append(lowerRepos, r)
		}
	}

	type fileResult struct {
		msgs []string
		err  error
	}
	results := make([]fileResult, len(files))
	checkOne := func(fp string) fileResult {
		data, err := os.ReadFile(fp)
		if err != nil {
			return fileResult{err: fmt.Errorf("read %s: %w", fp, err)}
		}
		var doc yaml.Node
		if err := yaml.Unmarshal(data, &doc); err != nil {
			return fileResult{err: fmt.Errorf("parse %s: %w", fp, err)}
		}
		refs := make([]usesRef, 0, 8)
		appendUsesRefs(&doc, &refs)
		var msgs []string
		for _, ref := range refs {
			if !shouldCheckActionRef(ref.value, lowerRepos) {
				continue
			}
			_, rev, ok := strings.Cut(ref.value, "@")
			if ok && isHexOfLen(rev, c.Length) {
				continue
			}
			msgs = append(
				msgs,
				fmt.Sprintf("line %d: %s is not pinned to a %d-hex commit", ref.line, ref.value, c.Length),
			)
		}
		return fileResult{msgs: msgs}
	}
	if len(files) <= 1 {
		for i, fp := range files {
			results[i] = checkOne(fp)
		}
	} else {
		workers := min(len(files), max(1, goruntime.GOMAXPROCS(0)))
		jobs := make(chan int, len(files))
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				for i := range jobs {
					results[i] = checkOne(files[i])
				}
			}()
		}
		for i := range files {
			jobs <- i
		}
		close(jobs)
		wg.Wait()
	}

	violations := 0
	for i, res := range results {
		if res.err != nil {
			return res.err
		}
		slashPath := filepath.ToSlash(files[i])
		for _, msg := range res.msgs {
			violations++
			gha.ErrorAnnotation(rt.Stderr, slashPath, msg)
		}
	}

	if violations > 0 {
		return &runtime.ExitError{
			Code:    runtime.ExitFailure,
			Err:     fmt.Errorf("%d unpinned action reference(s) found", violations),
			Printed: true,
		}
	}
	_, _ = fmt.Fprintf(rt.Stdout, "OK: %d YAML file(s) checked for %d-hex action pins\n", len(files), c.Length)
	return nil
}

type usesRef struct {
	line  int
	value string
}

func isHexOfLen(s string, want int) bool {
	if len(s) != want {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

func appendUsesRefs(node *yaml.Node, out *[]usesRef) {
	if node == nil {
		return
	}
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			k, v := node.Content[i], node.Content[i+1]
			if k.Kind == yaml.ScalarNode && k.Value == "uses" && v.Kind == yaml.ScalarNode {
				*out = append(*out, usesRef{line: v.Line, value: strings.TrimSpace(v.Value)})
				continue
			}
			appendUsesRefs(v, out)
		}
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, child := range node.Content {
			appendUsesRefs(child, out)
		}
	}
}

func shouldCheckActionRef(ref string, filterRepos []string) bool {
	if ref == "" ||
		strings.HasPrefix(ref, "./") ||
		strings.HasPrefix(ref, "$/") ||
		strings.HasPrefix(ref, "docker://") ||
		strings.HasPrefix(ref, "${{") {
		return false
	}
	if len(filterRepos) == 0 {
		return true
	}
	repoPart, _, _ := strings.Cut(ref, "@")
	lower := strings.ToLower(repoPart)
	for _, want := range filterRepos {
		if lower == want || strings.HasPrefix(lower, want+"/") {
			return true
		}
	}
	return false
}

// SarifNormalizeCmd normalizes govulncheck binary-mode SARIF output for GitHub code scanning.
type SarifNormalizeCmd struct {
	Input       string `arg:"" help:"Input SARIF file path (or '-' for stdin)."`
	Output      string `help:"Output file path (default: stdout)." name:"output" short:"o"`
	DefaultURI  string `default:"go.mod" help:"Default artifact URI when a result lacks locations." name:"default-uri"`
	DefaultLine int    `default:"1" help:"Default region startLine when a result lacks locations." name:"default-line"`
}

// Run deduplicates stacks and ensures every SARIF result has at least one location.
func (c *SarifNormalizeCmd) Run(rt *runtime.Runtime) error {
	if c.Input == "" {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: errors.New("missing SARIF input path")}
	}
	var raw []byte
	var err error
	if c.Input == "-" {
		raw, err = readAllReader(rt.Stdin)
	} else {
		raw, err = os.ReadFile(c.Input)
	}
	if err != nil {
		return fmt.Errorf("read SARIF %s: %w", c.Input, err)
	}
	normalized, err := NormalizeSARIF(raw, c.DefaultURI, c.DefaultLine)
	if err != nil {
		return err
	}
	if c.Output == "" {
		_, err = rt.Stdout.Write(normalized)
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.Output), 0o755); err != nil {
		return err
	}
	return os.WriteFile(c.Output, normalized, 0o600)
}
