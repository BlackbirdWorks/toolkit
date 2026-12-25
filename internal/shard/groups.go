package shard

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// GroupsCmd partitions packages into named unit groups plus tag-only integration/e2e groups.
type GroupsCmd struct {
	List  GroupsListCmd  `cmd:"" help:"Print the import paths belonging to a named test group."`
	Check GroupsCheckCmd `cmd:"" help:"Verify unit groups partition ./... and all tag-only tests are selected."`
}

// GroupOptions configures named test groups and build-tag classification.
type GroupOptions struct {
	Config              string            `help:"Optional YAML config defining groups, rest-group, all-group, build-tag, and e2e-pattern." name:"config"`
	Group               map[string]string `help:"Named unit group mapping (name=prefix1,prefix2)." mapsep:";" name:"group"`
	RestGroup           string            `default:"unit-rest" help:"Group name collecting unmatched packages." name:"rest-group"`
	AllGroup            string            `default:"unit-all" help:"Group name returning all packages." name:"all-group"`
	BuildTag            string            `default:"docker" help:"Build tag distinguishing integration/e2e tests." name:"build-tag"`
	E2EPattern          string            `default:"E2E" help:"Regex identifying E2E test functions." name:"e2e-pattern"`
	AllowEmptyTagGroups bool              `help:"Do not fail check when integration or e2e group selects zero packages." name:"allow-empty-tag-groups"`
	Dir                 string            `default:"." help:"Module root directory." name:"dir"`
}

// GroupsListCmd lists packages for one group.
type GroupsListCmd struct {
	GroupOptions
	Name string `arg:"" help:"Group name (configured unit group, rest-group, all-group, integration, or e2e)."`
}

// GroupsCheckCmd validates group partitioning and build-tag test coverage.
type GroupsCheckCmd struct {
	GroupOptions
}

type resolvedGroupCfg struct {
	groups              map[string][]string
	restGroup           string
	allGroup            string
	buildTag            string
	e2eRe               *regexp.Regexp
	allowEmptyTagGroups bool
	dir                 string
}

type testFact struct {
	pkg   string
	scope string // "only" or "any"
	file  string
	kind  string // "E2E" or "PLAIN"
}

type groupPlan struct {
	mod         string
	allPkgs     []string
	unitGroups  map[string][]string
	integration []string
	e2e         []string
	facts       []testFact
}

// Run prints packages for the requested group.
func (c *GroupsListCmd) Run(rt *runtime.Runtime) error {
	cfg, err := c.resolve()
	if err != nil {
		return err
	}
	plan, err := buildGroupPlan(rt, cfg)
	if err != nil {
		return err
	}
	var pkgs []string
	switch c.Name {
	case cfg.allGroup:
		pkgs = plan.allPkgs
	case "integration":
		pkgs = plan.integration
	case "e2e":
		pkgs = plan.e2e
	default:
		var ok bool
		pkgs, ok = plan.unitGroups[c.Name]
		if !ok {
			return &runtime.ExitError{Code: runtime.ExitUsage, Err: fmt.Errorf("unknown group %q", c.Name)}
		}
	}
	for _, p := range pkgs {
		_, _ = fmt.Fprintln(rt.Stdout, p)
	}
	return nil
}

// Run verifies unit group partitioning and tag-only test selection.
func (c *GroupsCheckCmd) Run(rt *runtime.Runtime) error {
	cfg, err := c.resolve()
	if err != nil {
		return err
	}
	plan, err := buildGroupPlan(rt, cfg)
	if err != nil {
		return err
	}

	counts := make(map[string]int, len(plan.allPkgs))
	for _, pkgs := range plan.unitGroups {
		for _, p := range pkgs {
			counts[p]++
		}
	}

	bad := false
	for _, p := range plan.allPkgs {
		if counts[p] != 1 {
			gha.ErrorAnnotation(rt.Stderr, "", fmt.Sprintf("unit shards assign %s %d times (expected 1)", p, counts[p]))
			bad = true
		}
	}

	e2eSet := toSet(plan.e2e)
	intSet := toSet(plan.integration)
	for _, f := range plan.facts {
		if f.kind == "E2E" && !e2eSet[f.pkg] {
			gha.ErrorAnnotation(rt.Stderr, "", fmt.Sprintf("%s: %s has an E2E test not selected by the e2e group", f.pkg, f.file))
			bad = true
		}
		if f.scope == "only" && f.kind == "PLAIN" && !intSet[f.pkg] {
			gha.ErrorAnnotation(rt.Stderr, "", fmt.Sprintf("%s: %s has a tag-only test not selected by the integration group", f.pkg, f.file))
			bad = true
		}
	}

	if !cfg.allowEmptyTagGroups {
		if len(plan.integration) == 0 {
			gha.ErrorAnnotation(rt.Stderr, "", "group integration selects no package")
			bad = true
		}
		if len(plan.e2e) == 0 {
			gha.ErrorAnnotation(rt.Stderr, "", "group e2e selects no package")
			bad = true
		}
	}

	if bad {
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New("test group check failed"), Printed: true}
	}
	_, _ = fmt.Fprintf(
		rt.Stdout,
		"OK: %d packages, shards partition them; integration=%d e2e=%d\n",
		len(plan.allPkgs), len(plan.integration), len(plan.e2e),
	)
	return nil
}

func (o GroupOptions) resolve() (*resolvedGroupCfg, error) {
	cfg := &resolvedGroupCfg{
		groups:              make(map[string][]string),
		restGroup:           o.RestGroup,
		allGroup:            o.AllGroup,
		buildTag:            o.BuildTag,
		allowEmptyTagGroups: o.AllowEmptyTagGroups,
		dir:                 o.Dir,
	}
	e2ePat := o.E2EPattern

	if o.Config != "" {
		raw, err := os.ReadFile(o.Config)
		if err != nil {
			return nil, fmt.Errorf("read group config %s: %w", o.Config, err)
		}
		var fileCfg struct {
			Groups              map[string][]string `yaml:"groups"`
			RestGroup           string              `yaml:"rest_group"`
			AllGroup            string              `yaml:"all_group"`
			BuildTag            string              `yaml:"build_tag"`
			E2EPattern          string              `yaml:"e2e_pattern"`
			AllowEmptyTagGroups *bool               `yaml:"allow_empty_tag_groups"`
		}
		if err := yaml.Unmarshal(raw, &fileCfg); err != nil {
			return nil, fmt.Errorf("parse group config %s: %w", o.Config, err)
		}
		for name, prefixes := range fileCfg.Groups {
			cfg.groups[name] = append([]string(nil), prefixes...)
		}
		if fileCfg.RestGroup != "" {
			cfg.restGroup = fileCfg.RestGroup
		}
		if fileCfg.AllGroup != "" {
			cfg.allGroup = fileCfg.AllGroup
		}
		if fileCfg.BuildTag != "" {
			cfg.buildTag = fileCfg.BuildTag
		}
		if fileCfg.E2EPattern != "" {
			e2ePat = fileCfg.E2EPattern
		}
		if fileCfg.AllowEmptyTagGroups != nil {
			cfg.allowEmptyTagGroups = *fileCfg.AllowEmptyTagGroups
		}
	}

	for name, csv := range o.Group {
		var prefixes []string
		for _, p := range strings.Split(csv, ",") {
			p = strings.Trim(strings.TrimSpace(p), "/")
			if p != "" {
				prefixes = append(prefixes, p)
			}
		}
		cfg.groups[name] = prefixes
	}

	re, err := regexp.Compile(e2ePat)
	if err != nil {
		return nil, fmt.Errorf("compile --e2e-pattern %q: %w", e2ePat, err)
	}
	cfg.e2eRe = re
	return cfg, nil
}

func buildGroupPlan(rt *runtime.Runtime, cfg *resolvedGroupCfg) (*groupPlan, error) {
	dirAbs, err := filepath.Abs(cfg.dir)
	if err != nil {
		return nil, err
	}
	modCmd := proc.Command(rt.Ctx, "go", "list", "-m", "-f", "{{.Path}}")
	modCmd.Dir = dirAbs
	modCmd.Env = append(os.Environ(), "GOWORK=off")
	modOut, err := modCmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list module path: %w", err)
	}
	mod := strings.TrimSpace(string(modOut))

	allPkgs, err := goListImportPaths(rt, dirAbs)
	if err != nil {
		return nil, err
	}

	unitGroups := make(map[string][]string, len(cfg.groups)+1)
	for name := range cfg.groups {
		unitGroups[name] = nil
	}
	unitGroups[cfg.restGroup] = nil

	groupNames := make([]string, 0, len(cfg.groups))
	for name := range cfg.groups {
		groupNames = append(groupNames, name)
	}
	sort.Strings(groupNames)

	for _, pkg := range allPkgs {
		matched := false
		for _, name := range groupNames {
			for _, prefix := range cfg.groups[name] {
				full := mod + "/" + strings.Trim(prefix, "/")
				if pkg == full || strings.HasPrefix(pkg, full+"/") {
					unitGroups[name] = append(unitGroups[name], pkg)
					matched = true
					break
				}
			}
		}
		if !matched {
			unitGroups[cfg.restGroup] = append(unitGroups[cfg.restGroup], pkg)
		}
	}

	facts, err := collectTestFacts(rt, dirAbs, cfg.buildTag, cfg.e2eRe)
	if err != nil {
		return nil, err
	}

	e2eSet := make(map[string]bool)
	intSet := make(map[string]bool)
	for _, f := range facts {
		if f.scope == "only" && f.kind == "E2E" {
			e2eSet[f.pkg] = true
		}
		if f.scope == "only" && f.kind == "PLAIN" {
			intSet[f.pkg] = true
		}
	}

	return &groupPlan{
		mod:         mod,
		allPkgs:     allPkgs,
		unitGroups:  unitGroups,
		integration: sortedKeys(intSet),
		e2e:         sortedKeys(e2eSet),
		facts:       facts,
	}, nil
}

func goListImportPaths(rt *runtime.Runtime, dirAbs string) ([]string, error) {
	cmd := proc.Command(rt.Ctx, "go", "list", "./...")
	cmd.Dir = dirAbs
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list ./...: %w", err)
	}
	var pkgs []string
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		p := strings.TrimSpace(sc.Text())
		if p != "" {
			pkgs = append(pkgs, p)
		}
	}
	sort.Strings(pkgs)
	return pkgs, nil
}

func collectTestFacts(rt *runtime.Runtime, dirAbs, buildTag string, e2eRe *regexp.Regexp) ([]testFact, error) {
	plainFiles, err := listTestFiles(rt, dirAbs, "")
	if err != nil {
		return nil, err
	}
	taggedFiles, err := listTestFiles(rt, dirAbs, buildTag)
	if err != nil {
		return nil, err
	}

	fset := token.NewFileSet()
	var facts []testFact
	for pkg, info := range taggedFiles {
		plain := toSet(plainFiles[pkg].files)
		for _, fname := range info.files {
			scope := "only"
			if plain[fname] {
				scope = "any"
			}
			full := filepath.Join(info.dir, fname)
			src, rErr := os.ReadFile(full)
			if rErr != nil {
				return nil, rErr
			}
			file, pErr := parser.ParseFile(fset, full, src, 0)
			if pErr != nil {
				continue
			}
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Recv != nil {
					continue
				}
				name := fn.Name.Name
				if name == "TestMain" || !strings.HasPrefix(name, "Test") {
					continue
				}
				kind := "PLAIN"
				if e2eRe.MatchString(name) {
					kind = "E2E"
				}
				facts = append(facts, testFact{pkg: pkg, scope: scope, file: fname, kind: kind})
			}
		}
	}
	return facts, nil
}

type pkgTestFiles struct {
	dir   string
	files []string
}

func listTestFiles(rt *runtime.Runtime, dirAbs, tag string) (map[string]pkgTestFiles, error) {
	args := []string{"list", "-e"}
	if tag != "" {
		args = append(args, "-tags="+tag)
	}
	args = append(args, "-f", `{{.ImportPath}}|{{.Dir}}|{{join .TestGoFiles ","}},{{join .XTestGoFiles ","}}`, "./...")

	cmd := proc.Command(rt.Ctx, "go", args...)
	cmd.Dir = dirAbs
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list test files (tags=%q): %w", tag, err)
	}

	res := make(map[string]pkgTestFiles)
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		parts := strings.SplitN(sc.Text(), "|", 3)
		if len(parts) != 3 {
			continue
		}
		var files []string
		for _, f := range strings.Split(parts[2], ",") {
			f = strings.TrimSpace(f)
			if f != "" {
				files = append(files, f)
			}
		}
		res[parts[0]] = pkgTestFiles{dir: parts[1], files: files}
	}
	return res, nil
}

func toSet(items []string) map[string]bool {
	s := make(map[string]bool, len(items))
	for _, item := range items {
		s[item] = true
	}
	return s
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
