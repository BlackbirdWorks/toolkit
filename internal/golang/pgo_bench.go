package golang

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"

	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// BenchCmd builds Go benchmark binaries per variant concurrently, runs interleaved rounds,
// and computes comparison tables concurrently via benchstat.
type BenchCmd struct {
	OutDir    string   `arg:"" help:"Output directory for compiled binaries, logs, and tables.txt."`
	Variants  []string `arg:"" help:"Variant specs in NAME=PROFILE form (PROFILE is a file path or 'off')."`
	Packages  []string `help:"Packages to benchmark." name:"packages" required:""`
	Dir       string   `default:"." help:"Repository root directory." name:"dir"`
	Tags      string   `default:"bench" help:"Build tags passed to go test -c." name:"tags"`
	Count     int      `default:"10" env:"PGO_BENCH_COUNT" help:"Interleaved benchmark rounds." name:"count"`
	BenchTime string   `default:"100ms" env:"PGO_BENCH_TIME" help:"-test.benchtime per run." name:"benchtime"`
	CPUs      string   `env:"PGO_BENCH_CPUS" help:"CPU list passed to taskset -c when available." name:"cpus"`
	GoCmd     string   `default:"go" env:"GOCMD" help:"Go executable to invoke." name:"go-cmd"`
	Benchstat string   `default:"benchstat" help:"benchstat executable to invoke." name:"benchstat"`
}

type variantSpec struct {
	name    string
	profile string
}

// Run compiles variant binaries concurrently, runs interleaved rounds, and runs benchstat concurrently.
func (c *BenchCmd) Run(rt *runtime.Runtime) error {
	if len(c.Variants) == 0 {
		return &runtime.ExitError{
			Code: runtime.ExitUsage,
			Err:  fmt.Errorf("at least one NAME=PROFILE variant is required"),
		}
	}
	variants := make([]variantSpec, 0, len(c.Variants))
	for _, raw := range c.Variants {
		name, prof, ok := strings.Cut(raw, "=")
		if !ok || name == "" || prof == "" {
			return &runtime.ExitError{
				Code: runtime.ExitUsage,
				Err:  fmt.Errorf("invalid variant %q (expected NAME=PROFILE)", raw),
			}
		}
		variants = append(variants, variantSpec{name: name, profile: prof})
	}
	if err := os.MkdirAll(c.OutDir, 0o750); err != nil {
		return err
	}
	absOut, err := filepath.Abs(c.OutDir)
	if err != nil {
		return err
	}
	absDir, err := filepath.Abs(c.Dir)
	if err != nil {
		return err
	}
	goBin := goOrDefault(c.GoCmd)
	benchstatBin := c.Benchstat
	if benchstatBin == "" {
		benchstatBin = "benchstat"
	}

	if err := c.compileAll(rt, goBin, absDir, absOut, variants); err != nil {
		return err
	}
	if err := c.runRounds(rt, absDir, absOut, variants); err != nil {
		return err
	}
	return c.writeTables(rt, benchstatBin, absOut, variants)
}

func pkgSlug(pkg string) string {
	trimmed := strings.TrimPrefix(pkg, "./")
	var slug string
	if trimmed == "." || trimmed == "" {
		slug = "root"
	} else {
		slug = strings.NewReplacer("/", "__", ".", "__").Replace(trimmed)
	}
	sum := sha256.Sum256([]byte(pkg))
	return slug + "_" + hex.EncodeToString(sum[:4])
}

func (c *BenchCmd) compileAll(
	rt *runtime.Runtime,
	goBin, absDir, absOut string,
	variants []variantSpec,
) error {
	type buildJob struct {
		v   variantSpec
		pkg string
	}
	var jobs []buildJob
	for _, v := range variants {
		if err := os.MkdirAll(filepath.Join(absOut, v.name), 0o750); err != nil {
			return err
		}
		for _, pkg := range c.Packages {
			jobs = append(jobs, buildJob{v: v, pkg: pkg})
		}
	}
	errs := make([]error, len(jobs))
	workers := min(len(jobs), max(1, goruntime.GOMAXPROCS(0)))
	ch := make(chan int, len(jobs))
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for i := range ch {
				job := jobs[i]
				slug := pkgSlug(job.pkg)
				binPath := filepath.Join(absOut, job.v.name, slug+".test")
				txtPath := filepath.Join(absOut, job.v.name, slug+".txt")
				if err := os.WriteFile(txtPath, nil, 0o600); err != nil {
					errs[i] = err
					continue
				}
				args := []string{"test", "-c"}
				if c.Tags != "" {
					args = append(args, "-tags="+c.Tags)
				}
				args = append(args, "-pgo="+job.v.profile, "-o", binPath, job.pkg)
				cmd := proc.Command(rt.Ctx, goBin, args...)
				cmd.Dir = absDir
				if out, err := cmd.CombinedOutput(); err != nil {
					errs[i] = fmt.Errorf(
						"build %s %s: %w: %s",
						job.v.name,
						job.pkg,
						err,
						strings.TrimSpace(string(out)),
					)
				}
			}
		}()
	}
	for i := range jobs {
		ch <- i
	}
	close(ch)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *BenchCmd) runRounds(rt *runtime.Runtime, absDir, absOut string, variants []variantSpec) error {
	useTaskset := false
	if c.CPUs != "" {
		if _, err := exec.LookPath("taskset"); err == nil {
			useTaskset = true
		}
	}
	rounds := c.Count
	if rounds <= 0 {
		rounds = 1
	}
	for range rounds {
		for _, v := range variants {
			for _, pkg := range c.Packages {
				slug := pkgSlug(pkg)
				binPath := filepath.Join(absOut, v.name, slug+".test")
				txtPath := filepath.Join(absOut, v.name, slug+".txt")
				benchArgs := []string{
					"-test.run", "^$",
					"-test.bench", ".",
					"-test.benchmem",
					"-test.count", "1",
					"-test.cpu", "1",
					"-test.benchtime", c.BenchTime,
				}
				execPath := binPath
				args := benchArgs
				if useTaskset {
					execPath = "taskset"
					args = append([]string{"-c", c.CPUs, binPath}, benchArgs...)
				}
				cmd := proc.Command(rt.Ctx, execPath, args...)
				cmd.Dir = filepath.Join(absDir, strings.TrimPrefix(pkg, "./"))
				out, err := cmd.Output()
				if err != nil {
					return fmt.Errorf("%s %s benchmark failed: %w", v.name, slug, err)
				}
				f, openErr := os.OpenFile(txtPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
				if openErr != nil {
					return openErr
				}
				_, wErr := f.Write(out)
				cErr := f.Close()
				if wErr != nil {
					return wErr
				}
				if cErr != nil {
					return cErr
				}
			}
		}
	}
	return nil
}

func (c *BenchCmd) writeTables(rt *runtime.Runtime, benchstatBin, absOut string, variants []variantSpec) error {
	tables := make([]string, len(c.Packages))
	errs := make([]error, len(c.Packages))
	workers := min(len(c.Packages), max(1, goruntime.GOMAXPROCS(0)))
	ch := make(chan int, len(c.Packages))
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for i := range ch {
				pkg := c.Packages[i]
				slug := pkgSlug(pkg)
				args := make([]string, 0, len(variants))
				for _, v := range variants {
					args = append(args, v.name+"="+filepath.Join(absOut, v.name, slug+".txt"))
				}
				out, err := proc.Command(rt.Ctx, benchstatBin, args...).Output()
				if err != nil {
					errs[i] = fmt.Errorf("benchstat %s: %w", pkg, err)
					continue
				}
				tables[i] = "### " + pkg + "\n" + string(out)
			}
		}()
	}
	for i := range c.Packages {
		ch <- i
	}
	close(ch)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	combined := strings.Join(tables, "")
	tablesPath := filepath.Join(absOut, "tables.txt")
	if err := os.WriteFile(tablesPath, []byte(combined), 0o600); err != nil {
		return err
	}
	_, _ = rt.Stdout.Write([]byte(combined))
	return nil
}
