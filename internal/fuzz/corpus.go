package fuzz

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/blackbirdworks/toolkit/internal/runtime"
)

var (
	strictDurRe = regexp.MustCompile(`^([0-9]+)(s|m)$`)
	byteSizeRe  = regexp.MustCompile(`(?i)^([0-9]+)\s*(b|kib|mib|gib|kb|mb|gb)?$`)
)

// CorpusCmd groups fuzz corpus management subcommands.
type CorpusCmd struct {
	Merge CorpusMergeCmd `cmd:"" help:"Replace per-target corpus directories present in --from inside --into."`
}

// CorpusMergeCmd merges updated per-target corpus directories into a combined corpus directory.
type CorpusMergeCmd struct {
	From string `help:"Directory containing updated per-target subdirectories." name:"from" required:""`
	Into string `help:"Combined corpus directory to update." name:"into" required:""`
}

// Run replaces only target subdirectories present in --from inside --into.
func (c *CorpusMergeCmd) Run(rt *runtime.Runtime) error {
	if err := os.MkdirAll(c.Into, 0o755); err != nil {
		return fmt.Errorf("create --into %s: %w", c.Into, err)
	}
	entries, err := os.ReadDir(c.From)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read --from %s: %w", c.From, err)
	}
	replaced := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			continue
		}
		src := filepath.Join(c.From, name)
		dst := filepath.Join(c.Into, name)
		if err := os.RemoveAll(dst); err != nil {
			return fmt.Errorf("remove old corpus %s: %w", dst, err)
		}
		if err := moveOrCopyDir(src, dst); err != nil {
			return fmt.Errorf("replace corpus %s: %w", dst, err)
		}
		replaced++
		_, _ = fmt.Fprintf(rt.Stdout, "updated corpus: %s\n", name)
	}
	_, _ = fmt.Fprintf(rt.Stdout, "merged %d target corpus directorie(s) into %s\n", replaced, c.Into)
	return nil
}

func moveOrCopyDir(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	return copyTree(src, dst)
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		return runtime.CopyFile(p, target, 0o644)
	})
}

// swapDir puts staged at dst. If the move fails, dst is put back as it was.
func swapDir(staged, dst string) error {
	backup := staged + ".old"
	if err := os.Rename(dst, backup); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(staged, dst); err != nil {
		_ = os.Rename(backup, dst)
		return err
	}
	_ = os.RemoveAll(backup)
	return nil
}

type targetLimits struct {
	MaxLen  int `yaml:"max_len"`
	Seconds int `yaml:"seconds"`
}

type fuzzConfig struct {
	Defaults targetLimits            `yaml:"defaults"`
	Targets  map[string]targetLimits `yaml:"targets"`
}

func loadFuzzConfig(path string) (fuzzConfig, error) {
	if path == "" {
		return fuzzConfig{}, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fuzzConfig{}, fmt.Errorf("read fuzz config %s: %w", path, err)
	}
	var cfg fuzzConfig
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return fuzzConfig{}, fmt.Errorf("parse fuzz config %s: %w", path, err)
	}
	return cfg, nil
}

func parseDurationSeconds(raw string, strictBounds bool) (int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	if strictBounds {
		m := strictDurRe.FindStringSubmatch(s)
		if m == nil {
			return 0, fmt.Errorf("duration %q must look like 30s or 5m", raw)
		}
		val, err := strconv.Atoi(m[1])
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q: %w", raw, err)
		}
		if m[2] == "m" {
			return val * 60, nil
		}
		return val, nil
	}
	if n, err := strconv.Atoi(s); err == nil {
		if n < 1 {
			return 0, fmt.Errorf("duration %q must be >= 1s", raw)
		}
		return n, nil
	}
	m := strictDurRe.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("duration %q must be seconds or <n>s/<n>m", raw)
	}
	val, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q: %w", raw, err)
	}
	if m[2] == "m" {
		val *= 60
	}
	if val < 1 {
		return 0, fmt.Errorf("duration %q must be >= 1s", raw)
	}
	return val, nil
}

func parseByteSize(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 8 * 1024 * 1024, nil
	}
	m := byteSizeRe.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("invalid byte size %q (e.g. 8MiB, 1024KB, 1048576)", raw)
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid byte size %q", raw)
	}
	switch strings.ToLower(m[2]) {
	case "", "b":
		return n, nil
	case "kib":
		return n * 1024, nil
	case "mib":
		return n * 1024 * 1024, nil
	case "gib":
		return n * 1024 * 1024 * 1024, nil
	case "kb":
		return n * 1000, nil
	case "mb":
		return n * 1000 * 1000, nil
	case "gb":
		return n * 1000 * 1000 * 1000, nil
	default:
		return 0, fmt.Errorf("unknown byte unit %q", m[2])
	}
}

func pruneCorpusDir(dir string, maxBytes int64) (count int, total int64, err error) {
	type fileEntry struct {
		path string
		size int64
	}
	var entries []fileEntry
	walkErr := filepath.WalkDir(dir, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil || d.IsDir() {
			return wErr
		}
		info, iErr := d.Info()
		if iErr != nil {
			return iErr
		}
		entries = append(entries, fileEntry{path: p, size: info.Size()})
		total += info.Size()
		return nil
	})
	if walkErr != nil {
		return 0, 0, walkErr
	}
	count = len(entries)
	if maxBytes <= 0 || total <= maxBytes {
		return count, total, nil
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].size != entries[j].size {
			return entries[i].size > entries[j].size
		}
		return entries[i].path < entries[j].path
	})
	for _, e := range entries {
		if total <= maxBytes {
			break
		}
		if rErr := os.Remove(e.path); rErr != nil {
			return count, total, rErr
		}
		total -= e.size
		count--
	}
	return count, total, nil
}
