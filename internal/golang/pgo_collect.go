package golang

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"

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

	type groupJob struct {
		name         string
		rawPath      string
		filteredPath string
		focus        string
		ignore       string
		hide         string
	}
	jobs := make([]groupJob, 0, len(cfg.Groups))
	for _, g := range cfg.Groups {
		rawPath, filteredPath, gErr := runCollectGroupTest(rt, goBin, c.Dir, absDir, pkg, timeout, cfg, g)
		if gErr != nil {
			return gErr
		}
		jobs = append(jobs, groupJob{
			name:         g.Name,
			rawPath:      rawPath,
			filteredPath: filteredPath,
			focus:        firstNonEmpty(g.Focus, cfg.Focus),
			ignore:       firstNonEmpty(g.Ignore, cfg.Ignore),
			hide:         firstNonEmpty(g.Hide, cfg.Hide),
		})
	}

	type filterResult struct {
		rawTotal string
		relTotal string
		err      error
	}
	results := make([]filterResult, len(jobs))
	filterOne := func(i int) {
		j := jobs[i]
		pprofArgs := []string{"tool", "pprof", "-proto"}
		if j.focus != "" {
			pprofArgs = append(pprofArgs, "-focus="+j.focus)
		}
		if j.ignore != "" {
			pprofArgs = append(pprofArgs, "-ignore="+j.ignore)
		}
		if j.hide != "" {
			pprofArgs = append(pprofArgs, "-hide="+j.hide)
		}
		pprofArgs = append(pprofArgs, "-output", j.filteredPath, j.rawPath)
		if out, fErr := proc.Command(rt.Ctx, goBin, pprofArgs...).CombinedOutput(); fErr != nil {
			results[i] = filterResult{
				err: fmt.Errorf("filter profile group %s: %w: %s", j.name, fErr, strings.TrimSpace(string(out))),
			}
			return
		}
		var rawTotal, relTotal string
		var swg sync.WaitGroup
		swg.Add(2)
		go func() {
			defer swg.Done()
			rawTotal = profileTotalSamples(rt.Ctx, goBin, j.rawPath)
		}()
		go func() {
			defer swg.Done()
			relTotal = profileTotalSamples(rt.Ctx, goBin, j.filteredPath)
		}()
		swg.Wait()
		results[i] = filterResult{rawTotal: rawTotal, relTotal: relTotal}
	}
	if len(jobs) <= 1 {
		for i := range jobs {
			filterOne(i)
		}
	} else {
		workers := min(len(jobs), max(1, goruntime.GOMAXPROCS(0)))
		ch := make(chan int, len(jobs))
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				for i := range ch {
					filterOne(i)
				}
			}()
		}
		for i := range jobs {
			ch <- i
		}
		close(ch)
		wg.Wait()
	}

	mergedInputs := make([]string, 0, len(jobs))
	for i, j := range jobs {
		if results[i].err != nil {
			return results[i].err
		}
		_, _ = fmt.Fprintf(rt.Stdout, "group %s: %s in the process, %s filtered\n",
			j.name, results[i].rawTotal, results[i].relTotal)
		mergedInputs = append(mergedInputs, j.filteredPath)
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
	if err != nil {
		return fmt.Errorf("report top nodes of %s: %w", absOut, err)
	}
	_, err = rt.Stdout.Write(topOut)
	return err
}

func runCollectGroupTest(
	rt *runtime.Runtime,
	goBin, workDir, absDir, pkg, timeout string,
	cfg CollectConfig,
	g CollectGroup,
) (string, string, error) {
	_, _ = fmt.Fprintf(rt.Stdout, "== profile group %s: %s\n", g.Name, g.Pattern)
	rawPath := filepath.Join(absDir, g.Name+".pprof")
	selfPath := filepath.Join(absDir, g.Name+".pb.gz")
	binPath := filepath.Join(absDir, g.Name+".test")
	filteredPath := filepath.Join(absDir, g.Name+".relay.pb.gz")

	_ = os.Remove(rawPath)
	_ = os.Remove(selfPath)
	_ = os.Remove(filteredPath)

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
	existing := make(map[string]struct{}, len(env))
	for _, kv := range env {
		if k, _, ok := strings.Cut(kv, "="); ok {
			existing[k] = struct{}{}
		}
	}
	merged := make(map[string]string)
	for _, src := range [][]string{cfg.DefaultEnv, g.Env} {
		for _, kv := range src {
			if k, v, ok := strings.Cut(kv, "="); ok {
				if _, preset := existing[k]; !preset {
					merged[k] = v
				}
			}
		}
	}
	for k, v := range merged {
		env = append(env, k+"="+v)
	}
	if cfg.ProfileEnv != "" && g.SelfProfile {
		env = append(env, cfg.ProfileEnv+"="+selfPath)
	}
	cmd.Env = env
	if err := cmd.Run(); err != nil {
		return "", "", fmt.Errorf("profile group %s failed: %w", g.Name, err)
	}

	if g.SelfProfile {
		info, sErr := os.Stat(selfPath)
		if sErr != nil || info.Size() == 0 {
			return "", "", fmt.Errorf("group %s wrote no self profile at %s", g.Name, selfPath)
		}
		if rErr := os.Rename(selfPath, rawPath); rErr != nil {
			return "", "", rErr
		}
	}
	info, err := os.Stat(rawPath)
	if err != nil || info.Size() == 0 {
		return "", "", fmt.Errorf("group %s wrote no CPU profile at %s", g.Name, rawPath)
	}
	return rawPath, filteredPath, nil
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
