package coverage

import (
	"bufio"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// LoadPatterns reads gitignore-like exclusion patterns from path, stripping
// comments and surrounding whitespace.
func LoadPatterns(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open exclude file %s: %w", path, err)
	}
	defer f.Close()

	var pats []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = line[:idx]
		}
		line = strings.TrimSpace(line)
		if line != "" {
			pats = append(pats, line)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read exclude file %s: %w", path, err)
	}
	return pats, nil
}

// CompilePatterns compiles gitignore-like repo-relative patterns into regexes.
// `*` and `?` stay inside a path segment, `**` crosses directories, and a
// trailing `/` or bare directory name excludes everything beneath it.
func CompilePatterns(pats []string) ([]*regexp.Regexp, error) {
	res := make([]*regexp.Regexp, 0, len(pats))
	for _, p := range pats {
		base := strings.TrimRight(p, "/")
		if base == "" {
			continue
		}
		re, err := regexp.Compile("^" + globToRegexp(base) + "(?:/.*)?$")
		if err != nil {
			return nil, fmt.Errorf("compile exclude pattern %q: %w", p, err)
		}
		res = append(res, re)
	}
	return res, nil
}

func globToRegexp(pat string) string {
	var b strings.Builder
	for i := 0; i < len(pat); {
		if strings.HasPrefix(pat[i:], "**/") {
			b.WriteString("(?:.*/)?")
			i += 3
			continue
		}
		if strings.HasPrefix(pat[i:], "**") {
			b.WriteString(".*")
			i += 2
			continue
		}
		switch pat[i] {
		case '*':
			b.WriteString("[^/]*")
		case '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(pat[i : i+1]))
		}
		i++
	}
	return b.String()
}

// CheckCodecov verifies that codecov.yml's top-level `ignore` list matches
// patterns as exact sets.
func CheckCodecov(codecovPath string, patterns []string) error {
	raw, err := os.ReadFile(codecovPath)
	if err != nil {
		return fmt.Errorf("read codecov config %s: %w", codecovPath, err)
	}
	var cfg struct {
		Ignore []string `yaml:"ignore"`
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("parse codecov config %s: %w", codecovPath, err)
	}

	inCodecov := make(map[string]struct{}, len(cfg.Ignore))
	for _, p := range cfg.Ignore {
		inCodecov[strings.TrimSpace(p)] = struct{}{}
	}
	inExcl := make(map[string]struct{}, len(patterns))
	for _, p := range patterns {
		inExcl[strings.TrimSpace(p)] = struct{}{}
	}

	var onlyCodecov, onlyExcl []string
	for p := range inCodecov {
		if _, ok := inExcl[p]; !ok {
			onlyCodecov = append(onlyCodecov, p)
		}
	}
	for p := range inExcl {
		if _, ok := inCodecov[p]; !ok {
			onlyExcl = append(onlyExcl, p)
		}
	}
	sort.Strings(onlyCodecov)
	sort.Strings(onlyExcl)

	if len(onlyCodecov) > 0 || len(onlyExcl) > 0 {
		return fmt.Errorf(
			"%s ignore list differs from exclusion patterns: only in codecov=%v, only in exclusions=%v",
			codecovPath, onlyCodecov, onlyExcl,
		)
	}
	return nil
}
