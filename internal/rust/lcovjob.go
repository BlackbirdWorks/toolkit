package rust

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
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"go.yaml.in/yaml/v3"

	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// coverageConfig describes the instrumented test jobs of a workspace.
type coverageConfig struct {
	// Feature is the cargo feature that gates test files with `#![cfg(feature = "<name>")]`.
	Feature string `yaml:"feature"`
	// Tests are glob patterns of the test files, such as crates/*/tests/*.rs.
	Tests []string `yaml:"tests"`
	// Env are KEY=VALUE entries added to the environment of every cargo run.
	Env []string `yaml:"env"`
	// TestArgs are passed to the test binaries of a gated job.
	TestArgs []string      `yaml:"testArgs"`
	Jobs     []coverageJob `yaml:"jobs"`
}

// coverageJob is one lcov file: every test of the workspace, the gated test files that Only and Skip
// select, or an external command against an instrumented build.
type coverageJob struct {
	Name  string   `yaml:"name"`
	Gated bool     `yaml:"gated"`
	Only  string   `yaml:"only"`
	Skip  string   `yaml:"skip"`
	Run   []string `yaml:"run"`
}

// CoverageTestCmd runs one instrumented test job and writes its lcov file.
type CoverageTestCmd struct {
	Job    string `arg:"" help:"Name of a job of the config."`
	Config string `required:"" help:"YAML file describing the jobs." name:"config"`
	Out    string `required:"" help:"LCOV file to write." name:"out"`
	Root   string `default:"." help:"Workspace root." name:"root"`
	Cargo  string `default:"cargo" help:"Path of cargo." name:"cargo"`
	JSON   bool   `help:"Write the result as JSON on stdout; command output goes to stderr." name:"json"`
}

type coverageStep struct {
	Command []string `json:"command"`
	OK      bool     `json:"ok"`
}

type coverageResult struct {
	Job   string         `json:"job"`
	Out   string         `json:"out"`
	Steps []coverageStep `json:"steps"`
	OK    bool           `json:"ok"`
}

type cargoRun struct {
	cmd    *CoverageTestCmd
	rt     *runtime.Runtime
	env    []string
	shell  bool // load `cargo llvm-cov show-env` before each command
	result coverageResult
}

// showEnv loads the build environment of cargo llvm-cov and runs the command. $0 is cargo.
const showEnv = `build_env=$("$0" llvm-cov show-env --sh) || exit; eval "$build_env"; exec "$@"`

// Run runs the job. It exits 1 when a command fails and 2 when the config or the test files cannot be used.
func (c *CoverageTestCmd) Run(rt *runtime.Runtime) error {
	cfg, job, err := c.load()
	if err != nil {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: err}
	}
	out, err := filepath.Abs(c.Out)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", c.Out, err)
	}
	var runs [][]string
	if job.Gated {
		if runs, err = c.gatedRuns(cfg, job); err != nil {
			return &runtime.ExitError{Code: runtime.ExitUsage, Err: err}
		}
	}

	r := &cargoRun{cmd: c, rt: rt, env: cfg.Env, result: coverageResult{Job: job.Name, Out: out}}
	err = r.job(rt.Ctx, job, runs, out)
	r.result.OK = err == nil
	if c.JSON {
		enc := json.NewEncoder(rt.Stdout)
		enc.SetIndent("", "  ")
		if encErr := enc.Encode(r.result); encErr != nil {
			return fmt.Errorf("write result: %w", encErr)
		}
	}
	return err
}

func (r *cargoRun) job(ctx context.Context, job coverageJob, runs [][]string, out string) error {
	cargo := r.cmd.Cargo
	if len(job.Run) > 0 {
		dir, err := r.targetDir(ctx)
		if err != nil {
			return err
		}
		r.env = append(slices.Clone(r.env), "CARGO_TARGET_DIR="+filepath.Join(dir, "llvm-cov-target"))
		r.shell = true
	}
	if err := r.step(ctx, cargo, "llvm-cov", "clean", "--workspace"); err != nil {
		return err
	}
	switch {
	case len(job.Run) > 0:
		if err := r.step(ctx, job.Run...); err != nil {
			return err
		}
	case job.Gated:
		for _, args := range runs {
			if err := r.step(ctx, append([]string{cargo}, args...)...); err != nil {
				return err
			}
		}
	default:
		if err := r.step(ctx, cargo, "llvm-cov", "--no-report", "--locked", "--workspace"); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o750); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	return r.step(ctx, cargo, "llvm-cov", "report", "--locked", "--lcov", "--output-path", out)
}

func (r *cargoRun) step(ctx context.Context, argv ...string) error {
	full := argv
	if r.shell {
		full = append([]string{"sh", "-c", showEnv, r.cmd.Cargo}, argv...)
	}
	stdout := r.rt.Stdout
	if r.cmd.JSON {
		stdout = r.rt.Stderr
	}
	err := r.exec(ctx, stdout, full)
	r.result.Steps = append(r.result.Steps, coverageStep{Command: argv, OK: err == nil})

	line := "ok   " + strings.Join(argv, " ")
	if err != nil {
		line = "FAIL " + strings.Join(argv, " ")
	}
	if _, wErr := fmt.Fprintln(stdout, line); wErr != nil {
		return fmt.Errorf("write result: %w", wErr)
	}
	if err != nil {
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: fmt.Errorf("%s: %w", strings.Join(argv, " "), err)}
	}
	return nil
}

func (r *cargoRun) exec(ctx context.Context, stdout io.Writer, argv []string) error {
	cmd := proc.Command(ctx, argv[0], argv[1:]...)
	cmd.Dir = r.cmd.Root
	cmd.Env = append(os.Environ(), r.env...)
	cmd.Stdout, cmd.Stderr = stdout, r.rt.Stderr
	return cmd.Run()
}

func (r *cargoRun) targetDir(ctx context.Context) (string, error) {
	var out bytes.Buffer
	if err := r.exec(
		ctx,
		&out,
		[]string{r.cmd.Cargo, "metadata", "--locked", "--no-deps", "--format-version", "1"},
	); err != nil {
		return "", fmt.Errorf("cargo metadata: %w", err)
	}
	var meta struct {
		TargetDirectory string `json:"target_directory"`
	}
	if err := json.Unmarshal(out.Bytes(), &meta); err != nil {
		return "", fmt.Errorf("parse cargo metadata: %w", err)
	}
	if meta.TargetDirectory == "" {
		return "", errors.New("cargo metadata names no target directory")
	}
	return meta.TargetDirectory, nil
}

func (c *CoverageTestCmd) load() (coverageConfig, coverageJob, error) {
	var cfg coverageConfig
	data, err := os.ReadFile(c.Config)
	if err != nil {
		return cfg, coverageJob{}, fmt.Errorf("open: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return cfg, coverageJob{}, fmt.Errorf("parse %s: %w", c.Config, err)
	}
	i := slices.IndexFunc(cfg.Jobs, func(j coverageJob) bool { return j.Name == c.Job })
	if i < 0 {
		return cfg, coverageJob{}, fmt.Errorf("%s has no job %q", c.Config, c.Job)
	}
	job := cfg.Jobs[i]
	switch {
	case job.Gated && len(job.Run) > 0:
		return cfg, job, fmt.Errorf("job %s: want gated or run, not both", job.Name)
	case job.Gated && (cfg.Feature == "" || len(cfg.Tests) == 0):
		return cfg, job, fmt.Errorf("job %s is gated: set feature and tests", job.Name)
	case !job.Gated && (job.Only != "" || job.Skip != ""):
		return cfg, job, fmt.Errorf("job %s: only and skip need gated", job.Name)
	}
	return cfg, job, nil
}

// gatedRuns returns one cargo argument list for each crate that has a selected test file behind the
// feature, so that only the crate under test is built with it.
func (c *CoverageTestCmd) gatedRuns(cfg coverageConfig, job coverageJob) ([][]string, error) {
	only, err := regexp.Compile(job.Only)
	if err != nil {
		return nil, fmt.Errorf("job %s: only: %w", job.Name, err)
	}
	skip, err := regexp.Compile(job.Skip)
	if err != nil {
		return nil, fmt.Errorf("job %s: skip: %w", job.Name, err)
	}
	files, err := testFiles(c.Root, cfg.Tests)
	if err != nil {
		return nil, err
	}

	named := fmt.Sprintf("feature = %q", cfg.Feature)
	gate := "#![cfg(" + named + ")]"
	mention := regexp.MustCompile(`feature\s*=\s*` + regexp.QuoteMeta(fmt.Sprintf("%q", cfg.Feature)))
	targets := make(map[string][]string)
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("read test file: %w", err)
		}
		lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
		if !slices.Contains(lines, gate) {
			// a file that names the feature in any other form would be left out without a word
			if mention.Match(data) {
				return nil, fmt.Errorf(
					"%s names the %s feature but is not gated by the line %s",
					file,
					cfg.Feature,
					gate,
				)
			}
			continue
		}
		name := strings.TrimSuffix(filepath.Base(file), ".rs")
		if (job.Only != "" && !only.MatchString(name)) || (job.Skip != "" && skip.MatchString(name)) {
			continue
		}
		abs, err := filepath.Abs(file)
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w", file, err)
		}
		crate, err := packageName(filepath.Dir(filepath.Dir(abs)))
		if err != nil {
			return nil, err
		}
		targets[crate] = append(targets[crate], "--test", name)
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("job %s: no test file behind the %s feature matches", job.Name, cfg.Feature)
	}

	crates := make([]string, 0, len(targets))
	for crate := range targets {
		crates = append(crates, crate)
	}
	slices.Sort(crates)

	runs := make([][]string, 0, len(crates))
	for _, crate := range crates {
		args := []string{"llvm-cov", "--no-report", "--locked", "--workspace", "--features", crate + "/" + cfg.Feature}
		args = append(args, targets[crate]...)
		if len(cfg.TestArgs) > 0 {
			args = append(append(args, "--"), cfg.TestArgs...)
		}
		runs = append(runs, args)
	}
	return runs, nil
}

// packageName reads the name that cargo knows the crate in dir by.
func packageName(dir string) (string, error) {
	var manifest struct {
		Package struct {
			Name string `toml:"name"`
		} `toml:"package"`
	}
	path := filepath.Join(dir, "Cargo.toml")
	if _, err := toml.DecodeFile(path, &manifest); err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	if manifest.Package.Name == "" {
		return "", fmt.Errorf("%s has no package name", path)
	}
	return manifest.Package.Name, nil
}

func testFiles(root string, patterns []string) ([]string, error) {
	var files []string
	for _, p := range patterns {
		found, err := filepath.Glob(filepath.Join(root, p))
		if err != nil {
			return nil, fmt.Errorf("tests pattern %s: %w", p, err)
		}
		files = append(files, found...)
	}
	slices.Sort(files)
	return slices.Compact(files), nil
}
