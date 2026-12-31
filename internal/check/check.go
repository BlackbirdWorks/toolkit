// Package check implements repository hygiene checks: go.sum shape validation,
// git diff path change filtering, and Dockerfile security checks.
package check

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/secretscan"
)

// Cmd groups check subcommands.
type Cmd struct {
	GoSum           GoSumCmd          `cmd:"" help:"Verify every line of every go.sum has the expected hash shape." name:"gosum"`
	Changes         ChangesCmd        `cmd:"" help:"Check changed git files against regex filters and write boolean outputs."`
	Dockerfiles     DockerfilesCmd    `cmd:"" help:"Verify Dockerfiles declare the required USER and ENTRYPOINT."`
	ActionPins      ActionPinsCmd     `cmd:"" help:"Require full commit SHA pins on GitHub Actions references." name:"action-pins"`
	SarifNormalize  SarifNormalizeCmd `cmd:"" help:"Normalize govulncheck binary-mode SARIF output for code scanning." name:"sarif-normalize"`
	SBOM            SBOMCmd           `cmd:"" help:"Verify SPDX JSON documents contain required exact package names." name:"sbom"`
	SecretsSelftest secretscan.Cmd    `cmd:"" help:"Plant secret shapes and require gitleaks to find each one." name:"secrets-selftest"`
}

// GoSumCmd validates go.sum files under Dir.
type GoSumCmd struct {
	Dir string `arg:"" optional:"" default:"." help:"Root directory to scan for go.sum files."`
}

// Run walks Dir for go.sum files and verifies every line matches the hash format.
func (c *GoSumCmd) Run(rt *runtime.Runtime) error {
	var files []string
	err := filepath.WalkDir(c.Dir, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules":
				if p != c.Dir {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if d.Name() == "go.sum" {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	slices.Sort(files)

	type fileResult struct {
		bad []int
		err error
	}
	results := make([]fileResult, len(files))
	if len(files) <= 1 {
		for i, p := range files {
			bad, fErr := GoSumFile(p)
			results[i] = fileResult{bad: bad, err: fErr}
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
					bad, fErr := GoSumFile(files[i])
					results[i] = fileResult{bad: bad, err: fErr}
				}
			}()
		}
		for i := range files {
			jobs <- i
		}
		close(jobs)
		wg.Wait()
	}

	failed := false
	for i, res := range results {
		if res.err != nil {
			return res.err
		}
		if len(res.bad) > 0 {
			failed = true
			gha.ErrorAnnotation(
				rt.Stderr,
				files[i],
				fmt.Sprintf("go.sum contains %d line(s) not matching hash shape: lines %v", len(res.bad), res.bad),
			)
		}
	}
	if failed {
		return &runtime.ExitError{
			Code:    runtime.ExitFailure,
			Err:     errors.New("go.sum shape check failed"),
			Printed: true,
		}
	}
	_, _ = fmt.Fprintf(rt.Stdout, "OK: %d go.sum file(s) validated\n", len(files))
	return nil
}

// GoSumFile returns 1-based line numbers that do not match the go.sum hash shape.
func GoSumFile(path string) ([]int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	var bad []int
	sc := bufio.NewScanner(f)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		if !validGoSumLine(sc.Bytes()) {
			bad = append(bad, lineNo)
		}
	}
	return bad, sc.Err()
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\v' || b == '\f' || b == '\r'
}

// validGoSumLine matches `^[^\s]+ v[^\s]+ h1:[A-Za-z0-9+/=]+$` without allocations.
func validGoSumLine(line []byte) bool {
	i, n := 0, len(line)
	if n == 0 || isASCIIWhitespace(line[0]) {
		return false
	}
	for i < n && !isASCIIWhitespace(line[i]) {
		i++
	}
	if i+5 >= n || line[i] != ' ' || line[i+1] != 'v' {
		return false
	}
	i += 2
	verStart := i
	for i < n && !isASCIIWhitespace(line[i]) {
		i++
	}
	if i == verStart || i+4 >= n || line[i] != ' ' || line[i+1] != 'h' || line[i+2] != '1' || line[i+3] != ':' {
		return false
	}
	i += 4
	for ; i < n; i++ {
		c := line[i]
		ok := (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '+' || c == '/' || c == '='
		if !ok {
			return false
		}
	}
	return true
}

// ChangesCmd computes changed files between two git refs and writes named boolean outputs.
type ChangesCmd struct {
	Base             string   `default:"HEAD^1" help:"Base git ref." name:"base"`
	Head             string   `default:"HEAD" help:"Head git ref." name:"head"`
	Event            string   `env:"GITHUB_EVENT_NAME" help:"GitHub event name." name:"event"`
	AlwaysTrueEvents []string `default:"push,workflow_dispatch,schedule" help:"Events that force all filters to true." name:"always-true-events"`
	Filter           []string `help:"Named regex filter (output=regex); true if any file matches." mapsep:";" name:"filter"`
	ExcludeFilter    []string `help:"Named inverse regex filter (output=regex); true if any file does NOT match." mapsep:";" name:"exclude-filter"`
	Dir              string   `default:"." help:"Git repository directory." name:"dir"`
}

// Run evaluates change filters and writes booleans to GITHUB_OUTPUT and stdout.
func (c *ChangesCmd) Run(rt *runtime.Runtime) error {
	outputs := make(map[string]string)

	forceAll := c.Event != "" && slices.Contains(c.AlwaysTrueEvents, c.Event)
	if forceAll {
		for _, spec := range c.Filter {
			if name, _, ok := strings.Cut(spec, "="); ok {
				outputs[name] = "true"
			}
		}
		for _, spec := range c.ExcludeFilter {
			if name, _, ok := strings.Cut(spec, "="); ok {
				outputs[name] = "true"
			}
		}
		return emitChangesOutputs(rt, outputs)
	}

	cmd := proc.Command(rt.Ctx, "git", "-C", c.Dir, "diff", "--name-only", c.Base, c.Head)
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("git diff %s %s: %w", c.Base, c.Head, err)
	}
	var changed []string
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line != "" {
			changed = append(changed, filepath.ToSlash(line))
		}
	}

	for _, spec := range c.Filter {
		name, pat, ok := strings.Cut(spec, "=")
		if !ok {
			return &runtime.ExitError{
				Code: runtime.ExitUsage,
				Err:  fmt.Errorf("invalid --filter %q (want name=regex)", spec),
			}
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			return fmt.Errorf("compile --filter %s: %w", name, err)
		}
		matched := false
		for _, f := range changed {
			if re.MatchString(f) {
				matched = true
				break
			}
		}
		outputs[name] = boolStr(matched)
	}

	for _, spec := range c.ExcludeFilter {
		name, pat, ok := strings.Cut(spec, "=")
		if !ok {
			return &runtime.ExitError{
				Code: runtime.ExitUsage,
				Err:  fmt.Errorf("invalid --exclude-filter %q (want name=regex)", spec),
			}
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			return fmt.Errorf("compile --exclude-filter %s: %w", name, err)
		}
		unmatched := false
		for _, f := range changed {
			if !re.MatchString(f) {
				unmatched = true
				break
			}
		}
		outputs[name] = boolStr(unmatched)
	}

	return emitChangesOutputs(rt, outputs)
}

func emitChangesOutputs(rt *runtime.Runtime, outputs map[string]string) error {
	for k, v := range outputs {
		_, _ = fmt.Fprintf(rt.Stdout, "%s=%s\n", k, v)
	}
	return gha.WriteOutputs(rt.OutputPath(), outputs)
}

// DockerfilesCmd checks that release Dockerfiles drop root and define an exec-form ENTRYPOINT.
type DockerfilesCmd struct {
	Files             []string `arg:"" help:"Dockerfile paths or globs."`
	RequireUser       string   `default:"65532:65532" help:"Expected USER directive value (empty to skip)." name:"require-user"`
	RequireEntrypoint bool     `default:"true" help:"Require exec-form ENTRYPOINT [...]." name:"require-entrypoint"`
}

// Run validates all matched Dockerfiles.
func (c *DockerfilesCmd) Run(rt *runtime.Runtime) error {
	var files []string
	for _, pat := range c.Files {
		matches, err := filepath.Glob(pat)
		if err != nil {
			return fmt.Errorf("glob %q: %w", pat, err)
		}
		if len(matches) == 0 {
			files = append(files, pat)
		} else {
			files = append(files, matches...)
		}
	}

	failed := false
	userRe := regexp.MustCompile(`^USER ` + regexp.QuoteMeta(c.RequireUser) + `$`)
	entryRe := regexp.MustCompile(`^ENTRYPOINT \[`)

	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return fmt.Errorf("read %s: %w", f, err)
		}
		hasUser := c.RequireUser == ""
		hasEntry := !c.RequireEntrypoint
		sc := bufio.NewScanner(bytes.NewReader(data))
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if !hasUser && userRe.MatchString(line) {
				hasUser = true
			}
			if !hasEntry && entryRe.MatchString(line) {
				hasEntry = true
			}
		}
		if !hasUser {
			gha.ErrorAnnotation(rt.Stderr, f, fmt.Sprintf("the image must run as USER %s", c.RequireUser))
			failed = true
		}
		if !hasEntry {
			gha.ErrorAnnotation(rt.Stderr, f, "the image must set an exec-form ENTRYPOINT [...]")
			failed = true
		}
	}
	if failed {
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New("dockerfile check failed"), Printed: true}
	}
	_, _ = fmt.Fprintf(rt.Stdout, "OK: %d Dockerfile(s) validated\n", len(files))
	return nil
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
