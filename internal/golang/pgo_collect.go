package golang

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// CollectConfig describes the Go PGO profile collection groups and pprof filters.
type CollectConfig struct {
	Package      string         `yaml:"package"`
	Focus        string         `yaml:"focus"`
	Ignore       string         `yaml:"ignore"`
	Hide         string         `yaml:"hide"`
	Timeout      string         `yaml:"timeout"`
	ProfileEnv   string         `yaml:"profileEnv"`
	DefaultEnv   []string       `yaml:"env"`
	Groups       []CollectGroup `yaml:"groups"`
	TopNodeCount int            `yaml:"topNodeCount"`
}

// CollectGroup describes one `go test` profiling invocation.
type CollectGroup struct {
	Name        string   `yaml:"name"`
	Tags        string   `yaml:"tags"`
	Pattern     string   `yaml:"pattern"`
	Focus       string   `yaml:"focus"`
	Ignore      string   `yaml:"ignore"`
	Hide        string   `yaml:"hide"`
	SelfProfile bool     `yaml:"selfProfile"`
	Env         []string `yaml:"env"`
}

// CollectCmd runs every configured profile group, filters samples via pprof, and merges into Out.
type CollectCmd struct {
	Config     string `help:"YAML file describing profile groups and pprof filters." name:"config" required:""`
	Out        string `arg:"" help:"Output merged pprof file path."`
	Dir        string `default:"." help:"Repository root / working directory." name:"dir"`
	ProfileDir string `env:"PGO_PROFILE_DIR" help:"Directory to retain per-group profiles (default: temporary dir)." name:"profile-dir"`
	GoCmd      string `default:"go" env:"GOCMD" help:"Go executable to invoke." name:"go-cmd"`
}

// Run executes each configured group sequentially with -pgo=off, filters samples, and merges into Out.
func (c *CollectCmd) Run(rt *runtime.Runtime) error {
	cfg, err := loadCollectConfig(c.Config)
	if err != nil {
		return err
	}
	goBin := goOrDefault(c.GoCmd)
	dir := c.ProfileDir
	if dir == "" {
		tmp, mErr := os.MkdirTemp("", "pgo-profile-*")
		if mErr != nil {
			return fmt.Errorf("create temp profile dir: %w", mErr)
		}
		defer func() { _ = os.RemoveAll(tmp) }()
		dir = tmp
	}
	if mkErr := os.MkdirAll(dir, 0o750); mkErr != nil {
		return fmt.Errorf("create profile dir %s: %w", dir, mkErr)
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	absOut, err := filepath.Abs(c.Out)
	if err != nil {
		return err
	}
	if mkErr := os.MkdirAll(filepath.Dir(absOut), 0o750); mkErr != nil {
		return fmt.Errorf("create output dir: %w", mkErr)
	}
	timeout := cfg.Timeout
	if timeout == "" {
		timeout = "60m"
	}
	pkg := cfg.Package
	if pkg == "" {
		pkg = "."
	}

	mergedInputs := make([]string, 0, len(cfg.Groups))
	for _, g := range cfg.Groups {
		filtered, gErr := runCollectGroup(rt, goBin, c.Dir, absDir, pkg, timeout, cfg, g)
		if gErr != nil {
			return gErr
		}
		mergedInputs = append(mergedInputs, filtered)
	}

	mergeArgs := append([]string{"tool", "pprof", "-proto", "-output", absOut}, mergedInputs...)
	if out, mErr := proc.Command(rt.Ctx, goBin, mergeArgs...).CombinedOutput(); mErr != nil {
		return fmt.Errorf("merge profiles into %s: %w: %s", absOut, mErr, strings.TrimSpace(string(out)))
	}
	topN := cfg.TopNodeCount
	if topN <= 0 {
		topN = 15
	}
	topOut, err := proc.Command(rt.Ctx, goBin, "tool", "pprof", "-top",
		fmt.Sprintf("-nodecount=%d", topN), absOut).Output()
	if err == nil {
		_, _ = rt.Stdout.Write(topOut)
	}
	return nil
}

func runCollectGroup(
	rt *runtime.Runtime,
	goBin, workDir, absDir, pkg, timeout string,
	cfg CollectConfig,
	g CollectGroup,
) (string, error) {
	_, _ = fmt.Fprintf(rt.Stdout, "== profile group %s: %s\n", g.Name, g.Pattern)
	rawPath := filepath.Join(absDir, g.Name+".pprof")
	selfPath := filepath.Join(absDir, g.Name+".pb.gz")
	binPath := filepath.Join(absDir, g.Name+".test")
	filteredPath := filepath.Join(absDir, g.Name+".relay.pb.gz")

	args := []string{"test"}
	if g.Tags != "" {
		args = append(args, "-tags="+g.Tags)
	}
	args = append(args, "-pgo=off", "-run", g.Pattern, "-count=1", "-timeout", timeout)
	if !g.SelfProfile {
		args = append(args, "-cpuprofile", rawPath)
	}
	args = append(args, "-o", binPath, pkg)

	cmd := proc.Command(rt.Ctx, goBin, args...)
	cmd.Dir = workDir
	cmd.Stdout = rt.Stdout
	cmd.Stderr = rt.Stderr
	env := os.Environ()
	env = append(env, cfg.DefaultEnv...)
	env = append(env, g.Env...)
	if cfg.ProfileEnv != "" && g.SelfProfile {
		env = append(env, cfg.ProfileEnv+"="+selfPath)
	}
	cmd.Env = env
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("profile group %s failed: %w", g.Name, err)
	}

	if g.SelfProfile {
		if info, err := os.Stat(selfPath); err == nil && info.Size() > 0 {
			if err := os.Rename(selfPath, rawPath); err != nil {
				return "", err
			}
		}
	}
	info, err := os.Stat(rawPath)
	if err != nil || info.Size() == 0 {
		return "", fmt.Errorf("group %s wrote no CPU profile at %s", g.Name, rawPath)
	}

	pprofArgs := []string{"tool", "pprof", "-proto"}
	focus := firstNonEmpty(g.Focus, cfg.Focus)
	ignore := firstNonEmpty(g.Ignore, cfg.Ignore)
	hide := firstNonEmpty(g.Hide, cfg.Hide)
	if focus != "" {
		pprofArgs = append(pprofArgs, "-focus="+focus)
	}
	if ignore != "" {
		pprofArgs = append(pprofArgs, "-ignore="+ignore)
	}
	if hide != "" {
		pprofArgs = append(pprofArgs, "-hide="+hide)
	}
	pprofArgs = append(pprofArgs, "-output", filteredPath, rawPath)
	if out, err := proc.Command(rt.Ctx, goBin, pprofArgs...).CombinedOutput(); err != nil {
		return "", fmt.Errorf("filter profile group %s: %w: %s", g.Name, err, strings.TrimSpace(string(out)))
	}
	rawTotal := profileTotalSamples(rt.Ctx, goBin, rawPath)
	relTotal := profileTotalSamples(rt.Ctx, goBin, filteredPath)
	_, _ = fmt.Fprintf(rt.Stdout, "group %s: %s in the process, %s filtered\n", g.Name, rawTotal, relTotal)
	return filteredPath, nil
}

func profileTotalSamples(ctx context.Context, goBin, path string) string {
	out, err := proc.Command(ctx, goBin, "tool", "pprof", "-top", "-nodecount=1", path).Output()
	if err != nil {
		return "unknown"
	}
	if m := pgoDurationRe.FindSubmatch(out); m != nil {
		return string(m[1])
	}
	return "unknown"
}

func loadCollectConfig(path string) (CollectConfig, error) {
	var cfg CollectConfig
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("read %s: %w", path, err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("parse %s: %w", path, err)
	}
	if len(cfg.Groups) == 0 {
		return cfg, fmt.Errorf("%s: groups is empty", path)
	}
	return cfg, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
