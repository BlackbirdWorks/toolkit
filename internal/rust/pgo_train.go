package rust

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// measureTail is how many lines of a failed measuring run are kept in the step log.
const measureTail = 60

// TrainCmd runs the training workload against an instrumented binary and collects its raw profiles.
type TrainCmd struct {
	Binary      string        `help:"Instrumented binary." name:"binary" required:""`
	RawDir      string        `help:"Directory the *.profraw files are written to." name:"raw-dir" required:""`
	Workload    string        `help:"Workload YAML file (env, prepare, run, rows)." name:"workload" required:""`
	Dir         string        `default:"." help:"Directory the workload commands run in." name:"dir"`
	TargetDir   string        `env:"CARGO_TARGET_DIR" help:"Cargo target directory (default: <dir>/target)." name:"target-dir"`
	Rustc       string        `default:"rustc" env:"RUSTC" help:"Path to rustc executable." name:"rustc"`
	StopTimeout time.Duration `default:"90s" help:"Wait after an interrupt before killing the workload." name:"stop-timeout"`
}

// Run trains the binary; it fails when the workload fails or no profile was written.
func (c *TrainCmd) Run(rt *runtime.Runtime) error {
	host, err := rustcHostTriple(rt, c.Rustc)
	if err != nil {
		return err
	}
	binary, err := filepath.Abs(c.Binary)
	if err != nil {
		return err
	}
	raw, err := filepath.Abs(c.RawDir)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(raw, 0o750); err != nil {
		return err
	}
	// a directory of this run's own: profiles already in --raw-dir say nothing about this run
	fresh, err := os.MkdirTemp(raw, "run-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(fresh) }()
	err = workloadRun{
		file: c.Workload, binary: binary, dir: c.Dir, targetDir: c.TargetDir, stopTimeout: c.StopTimeout,
		env: map[string]string{"LLVM_PROFILE_FILE": filepath.Join(fresh, "%m-%p.profraw")},
		out: rt.Stdout, errOut: rt.Stderr,
	}.run(rt)
	if err != nil {
		return err
	}
	written, err := filepath.Glob(filepath.Join(fresh, "*.profraw"))
	if err != nil {
		return err
	}
	if len(written) == 0 {
		return errors.New("the instrumented binary wrote no profile")
	}
	// merge reads --raw-dir itself
	for _, p := range written {
		if err = os.Rename(p, filepath.Join(raw, filepath.Base(p))); err != nil {
			return err
		}
	}
	notePGO(rt, "profile gathered on "+host)
	return nil
}

// ProfileCmd instruments, trains and merges on this machine.
type ProfileCmd struct {
	Target       string        `help:"Rust target triple, optional .glibc suffix (default: host)." name:"target"`
	Package      string        `help:"Cargo package name (-p)." name:"package" required:""`
	Binary       string        `help:"Binary name (defaults to --package)." name:"binary"`
	Out          string        `help:"Output .profdata path." name:"out" required:""`
	Workload     string        `help:"Workload YAML file." name:"workload" required:""`
	Builder      string        `default:"build" enum:"build,zigbuild" help:"Cargo builder." name:"builder"`
	Auditable    bool          `help:"Invoke cargo auditable <builder>." name:"auditable"`
	RemapPaths   bool          `help:"Add --remap-path-prefix flags." name:"remap-paths"`
	Dir          string        `default:"." help:"Cargo workspace directory." name:"dir"`
	TargetDir    string        `env:"CARGO_TARGET_DIR" help:"Cargo target directory (default: <dir>/target)." name:"target-dir"`
	Cargo        string        `default:"cargo" env:"CARGO" help:"Path to cargo executable." name:"cargo"`
	Rustc        string        `default:"rustc" env:"RUSTC" help:"Path to rustc executable." name:"rustc"`
	LLVMProfdata string        `help:"Explicit path to llvm-profdata (default: rustc sysroot)." name:"llvm-profdata"`
	StopTimeout  time.Duration `default:"90s" help:"Wait after an interrupt before killing the workload." name:"stop-timeout"`
}

// Run writes the merged profile to --out.
func (c *ProfileCmd) Run(rt *runtime.Runtime) error {
	target := c.Target
	if target == "" {
		host, err := rustcHostTriple(rt, c.Rustc)
		if err != nil {
			return err
		}
		target = host
	}
	out, err := filepath.Abs(c.Out)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "pgo-profile-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()
	instrumented := filepath.Join(work, "instrumented")
	raw := filepath.Join(work, "raw")

	err = (&InstrumentCmd{
		Target: target, Package: c.Package, Binary: c.Binary, Out: instrumented, Builder: c.Builder,
		Auditable: c.Auditable, RemapPaths: c.RemapPaths, Dir: c.Dir, TargetDir: c.TargetDir,
		Cargo: c.Cargo, Rustc: c.Rustc, StopTimeout: c.StopTimeout,
	}).Run(rt)
	if err != nil {
		return err
	}
	err = (&TrainCmd{
		Binary: instrumented, RawDir: raw, Workload: c.Workload, Dir: c.Dir, TargetDir: c.TargetDir,
		Rustc: c.Rustc, StopTimeout: c.StopTimeout,
	}).Run(rt)
	if err != nil {
		return err
	}
	return (&MergeCmd{RawDir: raw, Out: out, Rustc: c.Rustc, LLVMProfdata: c.LLVMProfdata}).Run(rt)
}

// CheckCmd runs the workload once against an optimised binary.
type CheckCmd struct {
	Binary      string        `help:"Optimised binary." name:"binary" required:""`
	Workload    string        `help:"Workload YAML file." name:"workload" required:""`
	Dir         string        `default:"." help:"Directory the workload commands run in." name:"dir"`
	TargetDir   string        `env:"CARGO_TARGET_DIR" help:"Cargo target directory (default: <dir>/target)." name:"target-dir"`
	Rustc       string        `default:"rustc" env:"RUSTC" help:"Path to rustc executable." name:"rustc"`
	StopTimeout time.Duration `default:"90s" help:"Wait after an interrupt before killing the workload." name:"stop-timeout"`
}

// Run fails when the binary does not answer the workload.
func (c *CheckCmd) Run(rt *runtime.Runtime) error {
	host, err := rustcHostTriple(rt, c.Rustc)
	if err != nil {
		return err
	}
	binary, err := filepath.Abs(c.Binary)
	if err != nil {
		return err
	}
	err = workloadRun{
		file: c.Workload, binary: binary, dir: c.Dir, targetDir: c.TargetDir, stopTimeout: c.StopTimeout,
		out: rt.Stdout, errOut: rt.Stderr,
	}.run(rt)
	if err != nil {
		return err
	}
	notePGO(rt, host+": the optimised binary answered the training workload")
	return nil
}

// MeasureCmd reports the workload numbers of a plain and an optimised binary. It never fails.
type MeasureCmd struct {
	Plain       string        `help:"Plain binary." name:"plain" required:""`
	Optimised   string        `help:"Optimised binary." name:"optimised" required:""`
	Workload    string        `help:"Workload YAML file; rows selects the reported lines." name:"workload" required:""`
	Dir         string        `default:"." help:"Directory the workload commands run in." name:"dir"`
	TargetDir   string        `env:"CARGO_TARGET_DIR" help:"Cargo target directory (default: <dir>/target)." name:"target-dir"`
	StopTimeout time.Duration `default:"90s" help:"Wait after an interrupt before killing the workload." name:"stop-timeout"`
}

// Run writes "<machine> <plain|PGO>: <row>" lines to stdout and the job summary.
func (c *MeasureCmd) Run(rt *runtime.Runtime) error {
	machine := machineName()
	plain, optimised := nonEmptyFile(c.Plain), nonEmptyFile(c.Optimised)
	if plain == "" || optimised == "" {
		notePGO(rt, machine+": plain against PGO not measured, there is no pair of binaries")
		return nil
	}
	// a bad workload file is found before the workload runs for minutes
	if w, rowsRe, loadErr := loadMeasured(c.Workload); loadErr != nil {
		notePGO(rt, fmt.Sprintf("%s: not measured, %v", machine, loadErr))
	} else {
		c.measurePair(rt, w, rowsRe, plain, optimised)
	}
	return nil
}

func (c *MeasureCmd) measurePair(rt *runtime.Runtime, w Workload, rowsRe *regexp.Regexp, plain, optimised string) {
	machine := machineName()
	for _, m := range []struct{ label, binary string }{{"plain", plain}, {"PGO", optimised}} {
		rows, out, err := c.measure(rt, w, rowsRe, m.binary)
		if rt.Ctx.Err() != nil {
			notePGO(rt, machine+": plain against PGO not measured, cancelled")
			return
		}
		if err != nil {
			lines := splitLines(out)
			for _, ln := range lines[max(0, len(lines)-measureTail):] {
				_, _ = fmt.Fprintln(rt.Stderr, ln)
			}
			_, _ = fmt.Fprintln(rt.Stderr, err)
			notePGO(rt, fmt.Sprintf(
				"%s %s: not measured, the workload failed (the step log has its last lines)", machine, m.label))
			continue
		}
		for _, row := range rows {
			notePGO(rt, fmt.Sprintf("%s %s: %s", machine, m.label, row))
		}
	}
}

func (c *MeasureCmd) measure(
	rt *runtime.Runtime, w Workload, rowsRe *regexp.Regexp, binary string,
) ([]string, string, error) {
	var stdout bytes.Buffer
	out := &lockedBuffer{}
	err := workloadRun{
		file: c.Workload, binary: binary, dir: c.Dir, targetDir: c.TargetDir, stopTimeout: c.StopTimeout,
		// the workload's own summary lines are not part of the report
		env: map[string]string{"GITHUB_STEP_SUMMARY": ""},
		// stderr is kept for the failure tail only: rows are read from stdout
		out: io.MultiWriter(&stdout, out), errOut: out,
	}.run(rt)
	if err != nil {
		return nil, out.String(), err
	}
	rows, err := w.rows(rowsRe, stdout.String())
	return rows, out.String(), err
}

// nonEmptyFile is the absolute path of a file with content, else "".
func nonEmptyFile(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	if info, statErr := os.Stat(abs); statErr != nil || info.IsDir() || info.Size() == 0 {
		return ""
	}
	return abs
}
