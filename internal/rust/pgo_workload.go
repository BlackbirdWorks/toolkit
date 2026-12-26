package rust

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// Workload is the training workload file. The run command starts the binary under test, sends it the
// requests, stops it so that the profile is written, and fails when an answer is wrong.
//
// Arguments of prepare and run may hold {binary} (the binary under test), {work} (a new empty directory,
// removed afterwards) and {target_dir} (the Cargo target directory).
type Workload struct {
	// Env is added to the environment of every command.
	Env map[string]string `yaml:"env"`
	// Prepare are commands run before Run, such as building a load generator.
	Prepare [][]string `yaml:"prepare"`
	// Run is the workload command.
	Run []string `yaml:"run"`
	// Rows is a regular expression: the lines of the workload output that measure reports.
	Rows string `yaml:"rows"`
}

func loadWorkload(path string) (Workload, error) {
	var w Workload
	raw, err := os.ReadFile(path)
	if err != nil {
		return w, fmt.Errorf("read workload: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&w); err != nil {
		return w, fmt.Errorf("parse workload %s: %w", path, err)
	}
	if len(w.Run) == 0 {
		return w, fmt.Errorf("workload %s: run is empty", path)
	}
	for _, argv := range w.Prepare {
		if len(argv) == 0 {
			return w, fmt.Errorf("workload %s: empty prepare command", path)
		}
	}
	if err := checkPlaceholders(w); err != nil {
		return w, fmt.Errorf("workload %s: %w", path, err)
	}
	return w, nil
}

var placeholderRe = regexp.MustCompile(`\{[A-Za-z_][A-Za-z0-9_]*\}`)

func checkPlaceholders(w Workload) error {
	known := []string{"{binary}", "{work}", "{target_dir}"}
	texts := slices.Concat(w.Run, slices.Concat(w.Prepare...))
	for _, v := range w.Env {
		texts = append(texts, v)
	}
	for _, text := range texts {
		for _, ph := range placeholderRe.FindAllString(text, -1) {
			if !slices.Contains(known, ph) {
				return fmt.Errorf("unknown placeholder %s (known: %s)", ph, strings.Join(known, " "))
			}
		}
	}
	return nil
}

// workloadRun is one execution of the workload against one binary.
type workloadRun struct {
	file        string
	binary      string
	dir         string
	targetDir   string
	env         map[string]string // on the run command only
	stopTimeout time.Duration
	out         io.Writer
	errOut      io.Writer
}

func (r workloadRun) run(rt *runtime.Runtime) error {
	w, err := loadWorkload(r.file)
	if err != nil {
		return err
	}
	rootAbs, err := filepath.Abs(r.dir)
	if err != nil {
		return err
	}
	targetDir := r.targetDir
	if targetDir == "" {
		targetDir = filepath.Join(rootAbs, "target")
	} else if targetDir, err = absFrom(rootAbs, targetDir); err != nil {
		return err
	}
	// an artifact download drops the executable bit
	info, err := os.Stat(r.binary)
	if err == nil {
		err = os.Chmod(r.binary, info.Mode().Perm()|0o111)
	}
	if err != nil {
		return fmt.Errorf("binary under test: %w", err)
	}
	work, err := os.MkdirTemp("", "pgo-workload-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()

	expand := strings.NewReplacer("{binary}", r.binary, "{work}", work, "{target_dir}", targetDir)
	exe := func(argv []string, extra map[string]string) error {
		args := make([]string, len(argv))
		for i, a := range argv {
			args[i] = expand.Replace(a)
		}
		env := map[string]string{"CARGO_TARGET_DIR": targetDir}
		for k, v := range w.Env {
			env[k] = expand.Replace(v)
		}
		for k, v := range extra {
			env[k] = v
		}
		cmd := proc.Command(rt.Ctx, args[0], args[1:]...)
		cmd.Dir = rootAbs
		cmd.Env = replaceEnv(os.Environ(), env)
		cmd.Stdout = r.out
		cmd.Stderr = r.errOut
		cmd.StopTimeout, cmd.Reap = r.stopTimeout, true
		err := cmd.Run()
		if ctxErr := rt.Ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}

	for _, argv := range w.Prepare {
		if err := exe(argv, nil); err != nil {
			return fmt.Errorf("prepare the workload: %w", err)
		}
	}
	if err := exe(w.Run, r.env); err != nil {
		return fmt.Errorf("workload failed: %w", err)
	}
	return nil
}

// loadMeasured loads a workload whose rows can be reported.
func loadMeasured(path string) (Workload, *regexp.Regexp, error) {
	w, err := loadWorkload(path)
	if err != nil {
		return w, nil, err
	}
	if w.Rows == "" {
		return w, nil, errors.New("the workload file names no rows to report")
	}
	re, err := regexp.Compile(w.Rows)
	if err != nil {
		return w, nil, fmt.Errorf("rows: %w", err)
	}
	return w, re, nil
}

func (w Workload) rows(re *regexp.Regexp, output string) ([]string, error) {
	var rows []string
	for _, ln := range splitLines(output) {
		if re.MatchString(ln) {
			rows = append(rows, ln)
		}
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("no line of the workload output matches rows %q", w.Rows)
	}
	return rows, nil
}
