package shard

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"sort"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// PackagesCmd shards Go packages using round-robin or LPT LOC balancing.
type PackagesCmd struct {
	Strategy        string   `default:"round-robin" enum:"round-robin,loc" help:"Sharding strategy: round-robin or loc." name:"strategy"`
	Index           int      `default:"0" help:"0-based shard index." name:"index"`
	Total           int      `default:"1" help:"Total number of shards." name:"total"`
	Check           bool     `help:"Verify shards form a complete disjoint partition of all packages." name:"check"`
	Patterns        []string `default:"./..." help:"Go package patterns to list." name:"patterns"`
	Tags            string   `help:"Comma-separated build tags passed to go list." name:"tags"`
	GolangciConfig  string   `help:"Optional .golangci.yml path to read run.build-tags from." name:"golangci-config"`
	Format          string   `default:"import" enum:"import,rel" help:"Output format: import path or repo-relative ./dir." name:"format"`
	Separator       string   `default:"newline" enum:"newline,space,comma" help:"Separator for printed package list." name:"separator"`
	CoverpkgExclude string   `help:"Regex of packages to exclude from emitted coverpkgs output." name:"coverpkg-exclude"`
	EmitCoverpkgs   bool     `help:"Also write comma-separated coverpkgs to GITHUB_OUTPUT." name:"emit-coverpkgs"`
	Dir             string   `default:"." help:"Working directory for go list." name:"dir"`
}

type pkgEntry struct {
	importPath string
	dir        string
	rel        string
	loc        int
}

// Run executes package sharding or partition verification.
func (c *PackagesCmd) Run(rt *runtime.Runtime) error {
	if c.Total < 1 {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: errors.New("--total must be >= 1")}
	}
	if !c.Check && (c.Index < 0 || c.Index >= c.Total) {
		return &runtime.ExitError{
			Code: runtime.ExitUsage,
			Err:  fmt.Errorf("--index %d out of range 0..%d", c.Index, c.Total-1),
		}
	}

	tags := c.Tags
	if tags == "" && c.GolangciConfig != "" {
		var err error
		tags, err = readGolangciBuildTags(c.GolangciConfig)
		if err != nil {
			return err
		}
	}

	dirAbs, err := filepath.Abs(c.Dir)
	if err != nil {
		return fmt.Errorf("resolve dir %s: %w", c.Dir, err)
	}
	// --check prints the lines of each shard whatever the strategy, so it counts them too.
	pkgs, err := listPackages(rt, dirAbs, tags, c.Patterns, c.Strategy == "loc" || c.Check)
	if err != nil {
		return err
	}

	shards := assignShards(pkgs, c.Total, c.Strategy)
	if c.Check {
		return verifyPackageShards(rt, pkgs, shards, c.Total)
	}

	selected := shards[c.Index]
	items := formatEntries(selected, c.Format)
	sep := separatorString(c.Separator)
	joined := strings.Join(items, sep)

	if joined != "" {
		_, _ = fmt.Fprintln(rt.Stdout, joined)
	}

	if len(items) == 0 {
		// go test with no package tests only the current folder and can pass, so say so.
		gha.WarningAnnotation(rt.Stderr, fmt.Sprintf(
			"shard %d of %d has no packages: skip the tests when count is 0", c.Index, c.Total))
	}

	outputs := map[string]string{
		"pkgs":  strings.Join(items, " "),
		"count": fmt.Sprintf("%d", len(items)),
	}
	if c.EmitCoverpkgs {
		coverItems, err := computeCoverpkgs(pkgs, c.CoverpkgExclude)
		if err != nil {
			return err
		}
		outputs["coverpkgs"] = strings.Join(coverItems, ",")
	}
	return gha.WriteOutputs(rt.OutputPath(), outputs)
}

func readGolangciBuildTags(cfgPath string) (string, error) {
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return "", fmt.Errorf("read golangci config %s: %w", cfgPath, err)
	}
	var cfg struct {
		Run struct {
			BuildTags []string `yaml:"build-tags"`
		} `yaml:"run"`
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return "", fmt.Errorf("parse golangci config %s: %w", cfgPath, err)
	}
	return strings.Join(cfg.Run.BuildTags, ","), nil
}

func listPackages(rt *runtime.Runtime, dirAbs, tags string, patterns []string, needLOC bool) ([]pkgEntry, error) {
	args := []string{"list", "-e"}
	if tags != "" {
		args = append(args, "-tags="+tags)
	}
	args = append(args, "-f", "{{.ImportPath}}|{{.Dir}}")
	args = append(args, patterns...)

	cmd := proc.Command(rt.Ctx, "go", args...)
	cmd.Dir = dirAbs
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}

	var pkgs []pkgEntry
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		imp, pkgDir, ok := strings.Cut(line, "|")
		if !ok {
			continue
		}
		rel, err := filepath.Rel(dirAbs, pkgDir)
		if err != nil {
			return nil, err
		}
		rel = filepath.ToSlash(rel)
		if rel == "" || rel == "." {
			rel = "."
		} else if !strings.HasPrefix(rel, "./") && !strings.HasPrefix(rel, "../") {
			rel = "./" + rel
		}
		pkgs = append(pkgs, pkgEntry{importPath: imp, dir: pkgDir, rel: rel})
	}
	if needLOC && len(pkgs) > 0 {
		if err := populatePackageLOC(pkgs); err != nil {
			return nil, err
		}
	}
	sort.Slice(pkgs, func(i, j int) bool {
		return pkgs[i].importPath < pkgs[j].importPath
	})
	return pkgs, nil
}

func populatePackageLOC(pkgs []pkgEntry) error {
	if len(pkgs) == 1 {
		buf := make([]byte, 32*1024)
		loc, err := countGoLOCWithBuf(pkgs[0].dir, buf)
		if err != nil {
			return err
		}
		pkgs[0].loc = loc
		return nil
	}
	errs := make([]error, len(pkgs))
	workers := min(len(pkgs), max(1, goruntime.GOMAXPROCS(0)))
	jobs := make(chan int, len(pkgs))
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			buf := make([]byte, 32*1024)
			for i := range jobs {
				loc, err := countGoLOCWithBuf(pkgs[i].dir, buf)
				if err != nil {
					errs[i] = err
					continue
				}
				pkgs[i].loc = loc
			}
		}()
	}
	for i := range pkgs {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func countGoLOCWithBuf(dir string, buf []byte) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, fmt.Errorf("read dir %s: %w", dir, err)
	}
	total := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		f, err := os.Open(filepath.Join(dir, e.Name()))
		if err != nil {
			return 0, err
		}
		n, cErr := countLines(f, buf)
		_ = f.Close()
		if cErr != nil {
			return 0, cErr
		}
		total += n
	}
	return total, nil
}

func countLines(r io.Reader, buf []byte) (int, error) {
	total := 0
	sawBytes := false
	lastByte := byte('\n')
	for {
		n, err := r.Read(buf)
		if n > 0 {
			sawBytes = true
			chunk := buf[:n]
			total += bytes.Count(chunk, []byte{'\n'})
			lastByte = chunk[n-1]
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
	}
	if sawBytes && lastByte != '\n' {
		total++
	}
	return total, nil
}

func assignShards(pkgs []pkgEntry, total int, strategy string) [][]pkgEntry {
	shards := make([][]pkgEntry, total)
	if strategy == "loc" {
		ordered := make([]pkgEntry, len(pkgs))
		copy(ordered, pkgs)
		sort.Slice(ordered, func(i, j int) bool {
			if ordered[i].loc != ordered[j].loc {
				return ordered[i].loc > ordered[j].loc
			}
			return ordered[i].rel < ordered[j].rel
		})
		loads := make([]int, total)
		for _, p := range ordered {
			best := 0
			for i := 1; i < total; i++ {
				if loads[i] < loads[best] {
					best = i
				}
			}
			loads[best] += p.loc
			shards[best] = append(shards[best], p)
		}
		for i := range shards {
			sort.Slice(shards[i], func(a, b int) bool {
				return shards[i][a].importPath < shards[i][b].importPath
			})
		}
		return shards
	}

	// Deterministic round-robin.
	for i, p := range pkgs {
		idx := i % total
		shards[idx] = append(shards[idx], p)
	}
	return shards
}

func verifyPackageShards(rt *runtime.Runtime, pkgs []pkgEntry, shards [][]pkgEntry, total int) error {
	seen := make(map[string]int, len(pkgs))
	for i, shard := range shards {
		loc := 0
		for _, p := range shard {
			loc += p.loc
			seen[p.importPath]++
		}
		_, _ = fmt.Fprintf(rt.Stdout, "shard %d: %d packages, %d LOC\n", i, len(shard), loc)
	}
	for _, p := range pkgs {
		if seen[p.importPath] != 1 {
			msg := fmt.Sprintf("package %s appeared %d times across shards", p.importPath, seen[p.importPath])
			gha.ErrorAnnotation(rt.Stderr, "", msg)
			return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
		}
	}
	_, _ = fmt.Fprintf(rt.Stdout, "OK: %d packages across %d shards, no gaps or duplicates\n", len(pkgs), total)
	return nil
}

func formatEntries(entries []pkgEntry, format string) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if format == "rel" {
			out = append(out, e.rel)
		} else {
			out = append(out, e.importPath)
		}
	}
	return out
}

func separatorString(sep string) string {
	switch sep {
	case "space":
		return " "
	case "comma":
		return ","
	default:
		return "\n"
	}
}

func computeCoverpkgs(pkgs []pkgEntry, excludePattern string) ([]string, error) {
	var re *regexp.Regexp
	if excludePattern != "" {
		var err error
		re, err = regexp.Compile(excludePattern)
		if err != nil {
			return nil, fmt.Errorf("compile --coverpkg-exclude: %w", err)
		}
	}
	out := make([]string, 0, len(pkgs))
	for _, p := range pkgs {
		if re != nil && re.MatchString(p.importPath) {
			continue
		}
		out = append(out, p.importPath)
	}
	return out, nil
}
