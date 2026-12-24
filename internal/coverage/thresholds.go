package coverage

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

type thresholdRule struct {
	pattern string
	min     float64
	re      *regexp.Regexp
	// fromConfig marks rules read from --config; only those follow the config metric.
	fromConfig bool
}

type thresholdConfig struct {
	total            *float64
	pkgDefault       *float64
	fileDefault      *float64
	packageOverrides []thresholdRule
	fileOverrides    []thresholdRule
	excludePatterns  []string
}

func loadThresholdConfig(c *ReportCmd) (thresholdConfig, error) {
	var cfg thresholdConfig
	if c.Config != "" {
		loaded, err := ParseThresholdConfigFile(c.Config)
		if err != nil {
			return cfg, err
		}
		cfg = loaded
	}
	for _, spec := range c.PackageMin {
		rule, err := parseThresholdSpec(spec, "--package-min")
		if err != nil {
			return cfg, err
		}
		cfg.packageOverrides = append(cfg.packageOverrides, rule)
	}
	for _, spec := range c.FileMin {
		rule, err := parseThresholdSpec(spec, "--file-min")
		if err != nil {
			return cfg, err
		}
		cfg.fileOverrides = append(cfg.fileOverrides, rule)
	}
	return cfg, nil
}

// ParseThresholdConfigFile parses a .testcoverage.yml-compatible threshold config file.
func ParseThresholdConfigFile(cfgPath string) (thresholdConfig, error) {
	var cfg thresholdConfig
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return cfg, fmt.Errorf("read coverage config %s: %w", cfgPath, err)
	}
	var doc struct {
		Threshold struct {
			Total   *float64 `yaml:"total"`
			Package *float64 `yaml:"package"`
			File    *float64 `yaml:"file"`
		} `yaml:"threshold"`
		Override []struct {
			Package   string  `yaml:"package"`
			File      string  `yaml:"file"`
			Path      string  `yaml:"path"`
			Threshold float64 `yaml:"threshold"`
		} `yaml:"override"`
		Exclude yaml.Node `yaml:"exclude"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return cfg, fmt.Errorf("parse coverage config %s: %w", cfgPath, err)
	}
	cfg.total = doc.Threshold.Total
	cfg.pkgDefault = doc.Threshold.Package
	cfg.fileDefault = doc.Threshold.File

	for _, ov := range doc.Override {
		switch {
		case strings.TrimSpace(ov.Package) != "":
			pat := strings.TrimSpace(ov.Package)
			re, err := compileSinglePattern(pat)
			if err != nil {
				return cfg, err
			}
			cfg.packageOverrides = append(
				cfg.packageOverrides,
				thresholdRule{pattern: pat, min: ov.Threshold, re: re, fromConfig: true},
			)
		case strings.TrimSpace(ov.File) != "":
			pat := strings.TrimSpace(ov.File)
			re, err := compileSinglePattern(pat)
			if err != nil {
				return cfg, err
			}
			cfg.fileOverrides = append(
				cfg.fileOverrides,
				thresholdRule{pattern: pat, min: ov.Threshold, re: re, fromConfig: true},
			)
		case strings.TrimSpace(ov.Path) != "":
			pat := strings.TrimSpace(ov.Path)
			re, err := compileSinglePattern(pat)
			if err != nil {
				return cfg, err
			}
			cfg.fileOverrides = append(
				cfg.fileOverrides,
				thresholdRule{pattern: pat, min: ov.Threshold, re: re, fromConfig: true},
			)
		}
	}

	switch doc.Exclude.Kind {
	case yaml.MappingNode:
		var exclMap struct {
			Paths    []string `yaml:"paths"`
			Packages []string `yaml:"packages"`
		}
		if err := doc.Exclude.Decode(&exclMap); err != nil {
			return cfg, fmt.Errorf("parse exclude mapping in %s: %w", cfgPath, err)
		}
		cfg.excludePatterns = append(cfg.excludePatterns, exclMap.Paths...)
		cfg.excludePatterns = append(cfg.excludePatterns, exclMap.Packages...)
	case yaml.SequenceNode:
		var exclSeq []struct {
			Paths    []string `yaml:"paths"`
			Packages []string `yaml:"packages"`
		}
		if err := doc.Exclude.Decode(&exclSeq); err != nil {
			return cfg, fmt.Errorf("parse exclude list in %s: %w", cfgPath, err)
		}
		for _, item := range exclSeq {
			cfg.excludePatterns = append(cfg.excludePatterns, item.Paths...)
			cfg.excludePatterns = append(cfg.excludePatterns, item.Packages...)
		}
	}
	return cfg, nil
}

func parseThresholdSpec(spec, flagName string) (thresholdRule, error) {
	pat, valStr, ok := strings.Cut(spec, "=")
	pat = strings.TrimSpace(pat)
	valStr = strings.TrimSpace(valStr)
	if !ok || pat == "" || valStr == "" {
		return thresholdRule{}, fmt.Errorf("invalid %s %q (want PATTERN=PCT)", flagName, spec)
	}
	minVal, err := strconv.ParseFloat(valStr, 64)
	if err != nil {
		return thresholdRule{}, fmt.Errorf("invalid %s percentage %q: %w", flagName, valStr, err)
	}
	re, err := compileSinglePattern(pat)
	if err != nil {
		return thresholdRule{}, err
	}
	return thresholdRule{pattern: pat, min: minVal, re: re}, nil
}

func compileSinglePattern(pat string) (*regexp.Regexp, error) {
	base := strings.TrimRight(pat, "/")
	if base == "" {
		return nil, fmt.Errorf("empty threshold pattern %q", pat)
	}
	re, err := regexp.Compile("^" + globToRegexp(base) + "(?:/.*)?$")
	if err != nil {
		return nil, fmt.Errorf("compile pattern %q: %w", pat, err)
	}
	return re, nil
}

func (tc thresholdConfig) check(
	byPkg map[string]aggCounts,
	byFile map[string]aggCounts,
	mods map[string]string,
	cfgStmt bool,
) []string {
	var violations []string

	if tc.pkgDefault != nil || len(tc.packageOverrides) > 0 {
		pkgs := make([]string, 0, len(byPkg))
		for p := range byPkg {
			pkgs = append(pkgs, p)
		}
		sort.Strings(pkgs)
		for _, pkg := range pkgs {
			agg := byPkg[pkg]
			impPkg := pkg
			if len(mods) > 0 {
				impPkg = toImportPath(pkg, mods)
			}
			minReq := tc.pkgDefault
			stmt := cfgStmt
			matched := false
			for _, ov := range tc.packageOverrides {
				if ov.re.MatchString(pkg) || ov.re.MatchString(impPkg) {
					m := ov.min
					minReq = &m
					stmt = ov.fromConfig && cfgStmt
					matched = true
				}
			}
			if (matched || tc.pkgDefault != nil) && minReq != nil && agg.pct(stmt) < *minReq {
				violations = append(
					violations,
					fmt.Sprintf(
						"package %s %s %.2f%% is below minimum %.2f%%",
						pkg,
						metricName(stmt),
						agg.pct(stmt),
						*minReq,
					),
				)
			}
		}
	}

	if tc.fileDefault != nil || len(tc.fileOverrides) > 0 {
		files := make([]string, 0, len(byFile))
		for f := range byFile {
			files = append(files, f)
		}
		sort.Strings(files)
		for _, file := range files {
			agg := byFile[file]
			impFile := file
			if len(mods) > 0 {
				impFile = toImportPath(file, mods)
			}
			minReq := tc.fileDefault
			stmt := cfgStmt
			matched := false
			for _, ov := range tc.fileOverrides {
				if ov.re.MatchString(file) || ov.re.MatchString(impFile) {
					m := ov.min
					minReq = &m
					stmt = ov.fromConfig && cfgStmt
					matched = true
				}
			}
			if (matched || tc.fileDefault != nil) && minReq != nil && agg.pct(stmt) < *minReq {
				violations = append(
					violations,
					fmt.Sprintf(
						"file %s %s %.2f%% is below minimum %.2f%%",
						file,
						metricName(stmt),
						agg.pct(stmt),
						*minReq,
					),
				)
			}
		}
	}

	return violations
}

func (a aggCounts) pct(stmt bool) float64 {
	if stmt {
		return pct(a.stmtsCovered, a.stmtsTotal)
	}
	return pct(a.linesCovered, a.linesTotal)
}

func metricName(stmt bool) string {
	if stmt {
		return "statement coverage"
	}
	return "line coverage"
}
