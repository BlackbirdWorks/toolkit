// Package secretscan proves that a gitleaks config finds the secret shapes it is meant to find, and
// nothing in placeholders and innocent code.
package secretscan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
	"go.yaml.in/yaml/v3"

	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// samples is the file that lists the planted shapes.
type samples struct {
	// Split is removed from every line before it is written, so that the file itself matches no rule.
	Split string `yaml:"split"`
	// RequireRules selects the rule ids of the gitleaks config that at least one shape must hit.
	RequireRules string `yaml:"requireRules"`
	// Found are shapes that must give a finding.
	Found []sample `yaml:"found"`
	// Clean are files that must give none.
	Clean []sample `yaml:"clean"`
}

type sample struct {
	Name  string   `yaml:"name"`
	File  string   `yaml:"file"`
	Lines []string `yaml:"lines"`
}

type finding struct {
	RuleID    string `json:"RuleID"`
	File      string `json:"File"`
	StartLine int    `json:"StartLine"`
}

type result struct {
	Check  string `json:"check"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

type report struct {
	Results []result `json:"results"`
	Failed  int      `json:"failed"`
}

func (r *report) add(check string, ok bool, detail string) {
	r.Results = append(r.Results, result{Check: check, OK: ok, Detail: detail})
	if !ok {
		r.Failed++
	}
}

// Cmd runs the self-test.
type Cmd struct {
	Config         string `required:"" help:"YAML file of the planted shapes." name:"config"`
	GitleaksConfig string `default:".gitleaks.toml" help:"Gitleaks config under test." name:"gitleaks-config"`
	Gitleaks       string `default:"gitleaks" help:"Path of gitleaks." name:"gitleaks"`
	JSON           bool   `help:"Write the result as JSON on stdout." name:"json"`
}

// Run plants the shapes and scans them. It exits 1 on a failed check and 2 when the scan cannot be done.
func (c *Cmd) Run(rt *runtime.Runtime) error {
	rep, err := c.test(rt.Ctx)
	if err != nil {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: err}
	}
	if err := c.write(rt.Stdout, rep); err != nil {
		return fmt.Errorf("write report: %w", err)
	}
	if rep.Failed > 0 {
		return &runtime.ExitError{
			Code: runtime.ExitFailure,
			Err:  fmt.Errorf("%d secret self-test checks failed", rep.Failed),
		}
	}
	return nil
}

func (c *Cmd) write(w io.Writer, rep report) error {
	if c.JSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	for _, r := range rep.Results {
		state := "ok  "
		if !r.OK {
			state = "FAIL"
		}
		if _, err := fmt.Fprintf(w, "%s %s: %s\n", state, r.Check, r.Detail); err != nil {
			return err
		}
	}
	return nil
}

func (c *Cmd) test(ctx context.Context) (report, error) {
	var rep report
	s, err := load(c.Config)
	if err != nil {
		return rep, err
	}
	rules, err := requiredRules(c.GitleaksConfig, s.RequireRules)
	if err != nil {
		return rep, err
	}
	cfg, err := filepath.Abs(c.GitleaksConfig)
	if err != nil {
		return rep, fmt.Errorf("resolve gitleaks config: %w", err)
	}
	work, err := os.MkdirTemp("", "secrets-selftest-")
	if err != nil {
		return rep, fmt.Errorf("create work directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(work) }()

	pos, neg := filepath.Join(work, "found"), filepath.Join(work, "clean")
	for _, shape := range s.Found {
		if err = plant(filepath.Join(pos, shape.Name), shape, s.Split); err != nil {
			return rep, err
		}
	}
	for _, shape := range s.Clean {
		if err = plant(filepath.Join(neg, shape.Name), shape, s.Split); err != nil {
			return rep, err
		}
	}

	found, err := c.scan(ctx, cfg, pos, filepath.Join(work, "found.json"))
	if err != nil {
		return rep, err
	}
	for _, shape := range s.Found {
		n, dir := 0, "/"+filepath.ToSlash(filepath.Join("found", shape.Name))+"/"
		for _, f := range found {
			if strings.Contains(filepath.ToSlash(f.File), dir) {
				n++
			}
		}
		if n > 0 {
			rep.add(shape.Name, true, fmt.Sprintf("%d finding(s)", n))
		} else {
			rep.add(shape.Name, false, "no finding, the rules miss this shape")
		}
	}
	for _, id := range rules {
		hit := false
		for _, f := range found {
			hit = hit || f.RuleID == id
		}
		if hit {
			rep.add("rule "+id, true, "hit by a planted shape")
		} else {
			rep.add("rule "+id, false, "no planted shape reaches it")
		}
	}

	if len(s.Clean) == 0 {
		return rep, nil
	}
	clean, err := c.scan(ctx, cfg, neg, filepath.Join(work, "clean.json"))
	if err != nil {
		return rep, err
	}
	const innocent = "placeholder and innocent forms"
	if len(clean) == 0 {
		rep.add(innocent, true, "0 findings")
	}
	for _, f := range clean {
		name := filepath.ToSlash(f.File)
		if rel, err := filepath.Rel(neg, f.File); err == nil {
			name = filepath.ToSlash(rel)
		}
		rep.add(innocent, false, fmt.Sprintf("%s:%d %s", name, f.StartLine, f.RuleID))
	}
	return rep, nil
}

// scan runs gitleaks over dir. The redacted report holds no secret.
func (c *Cmd) scan(ctx context.Context, cfg, dir, out string) ([]finding, error) {
	var stderr bytes.Buffer
	cmd := proc.Command(ctx, c.Gitleaks, "dir", dir, "--config", cfg, "--max-decode-depth", "0", "--no-banner",
		"--no-color", "--redact", "--exit-code", "0", "-l", "error", "-r", out, "-f", "json")
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("gitleaks: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	data, err := os.ReadFile(out)
	if err != nil {
		return nil, fmt.Errorf("read gitleaks report: %w", err)
	}
	var findings []finding
	if err := json.Unmarshal(data, &findings); err != nil {
		return nil, fmt.Errorf("parse gitleaks report: %w", err)
	}
	return findings, nil
}

func load(path string) (samples, error) {
	var s samples
	data, err := os.ReadFile(path)
	if err != nil {
		return s, fmt.Errorf("open: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil {
		return s, fmt.Errorf("parse %s: %w", path, err)
	}
	if len(s.Found) == 0 {
		return s, errors.New("found lists no shape")
	}
	for _, list := range [][]sample{s.Found, s.Clean} {
		seen := map[string]bool{}
		for _, shape := range list {
			switch {
			case !filepath.IsLocal(shape.Name) || !filepath.IsLocal(shape.File):
				return s, fmt.Errorf(
					"shape %q: name and file must be relative paths below the work directory",
					shape.Name,
				)
			case seen[shape.Name+"/"+shape.File]:
				return s, fmt.Errorf("shape %q lists %s twice", shape.Name, shape.File)
			}
			seen[shape.Name+"/"+shape.File] = true
		}
	}
	return s, nil
}

// requiredRules lists the rule ids of the gitleaks config that match pattern.
func requiredRules(path, pattern string) ([]string, error) {
	var cfg struct {
		Rules []struct {
			ID string `toml:"id"`
		} `toml:"rules"`
	}
	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		return nil, fmt.Errorf("read gitleaks config: %w", err)
	}
	if pattern == "" {
		return nil, nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("requireRules: %w", err)
	}
	var ids []string
	for _, rule := range cfg.Rules {
		if re.MatchString(rule.ID) {
			ids = append(ids, rule.ID)
		}
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("requireRules %q matches no rule of %s", pattern, path)
	}
	return ids, nil
}

func plant(dir string, shape sample, split string) error {
	path := filepath.Join(dir, shape.File)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("plant %s: %w", shape.Name, err)
	}
	var text strings.Builder
	for _, line := range shape.Lines {
		if split != "" {
			line = strings.ReplaceAll(line, split, "")
		}
		text.WriteString(line + "\n")
	}
	if err := os.WriteFile(path, []byte(text.String()), 0o600); err != nil {
		return fmt.Errorf("plant %s: %w", shape.Name, err)
	}
	return nil
}
