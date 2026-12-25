package rust

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// PGOCmd groups Rust profile-guided optimisation build and adoption subcommands.
// Note: instrument and build MUST use the same builder (cargo build vs cargo zigbuild)
// on the same host architecture so build-script and proc-macro metadata hashes match.
type PGOCmd struct {
	Instrument InstrumentCmd `cmd:"" help:"Build an instrumented Rust binary with -Cprofile-generate."`
	Merge      MergeCmd      `cmd:"" help:"Merge .profraw files into a .profdata file via llvm-profdata."`
	Build      BuildCmd      `cmd:"" help:"Build an optimised Rust binary with -Cprofile-use and verify missing-function count."`
	Adopt      AdoptCmd      `cmd:"" help:"Replace plain prebuilt binaries with optimised binaries and warn loudly for fallbacks."`
	Train      TrainCmd      `cmd:"" help:"Run the training workload against an instrumented binary."`
	Profile    ProfileCmd    `cmd:"" help:"Instrument, train and merge on this machine."`
	Check      CheckCmd      `cmd:"" help:"Run the training workload once against an optimised binary."`
	Ship       ShipCmd       `cmd:"" help:"Optimise the native and cross targets, each falling back to plain."`
	Measure    MeasureCmd    `cmd:"" help:"Report plain against optimised numbers; never fails."`
}

// InstrumentCmd builds an instrumented binary for collecting raw profiles.
type InstrumentCmd struct {
	Target     string `help:"Rust target triple (optional .glibc suffix for zigbuild)." name:"target" required:""`
	Package    string `help:"Cargo package name (-p)." name:"package" required:""`
	Binary     string `help:"Output binary name inside target/<triple>/release (defaults to --package)." name:"binary"`
	Out        string `help:"Destination path for instrumented binary." name:"out" required:""`
	Builder    string `default:"build" enum:"build,zigbuild" help:"Cargo builder (build or zigbuild)." name:"builder"`
	Auditable  bool   `help:"Invoke cargo auditable <builder> instead of cargo <builder>." name:"auditable"`
	RemapPaths bool   `help:"Add --remap-path-prefix flags to avoid embedding local paths." name:"remap-paths"`
	Dir        string `default:"." help:"Cargo workspace directory." name:"dir"`
	TargetDir  string `env:"CARGO_TARGET_DIR" help:"Cargo target directory (default: <dir>/target)." name:"target-dir"`
	Cargo      string `default:"cargo" env:"CARGO" help:"Path to cargo executable." name:"cargo"`
	Rustc      string `default:"rustc" env:"RUSTC" help:"Path to rustc executable." name:"rustc"`

	StopTimeout time.Duration `default:"90s" help:"Wait after an interrupt before killing cargo." name:"stop-timeout"`
}

// Run builds the instrumented binary and installs it to --out with mode 0755 on success.
func (c *InstrumentCmd) Run(rt *runtime.Runtime) error {
	rootAbs, err := filepath.Abs(c.Dir)
	if err != nil {
		return err
	}
	outAbs, err := absFrom(rootAbs, c.Out)
	if err != nil {
		return err
	}
	targetDir := c.TargetDir
	if targetDir == "" {
		targetDir = filepath.Join(rootAbs, "target")
	}
	host, err := rustcHostTriple(rt, c.Rustc)
	if err != nil {
		return err
	}
	triple := stripGlibc(c.Target)
	binName := c.Binary
	if binName == "" {
		binName = c.Package
	}

	genDir := filepath.Join(targetDir, "pgo-generate")
	rustflags := "-Cprofile-generate=/nonexistent"
	if c.RemapPaths {
		rustflags = buildRemapFlags(rt, rootAbs, targetDir) + " " + rustflags
	}
	if existing := gha.Lookup(rt.LookupEnv, "RUSTFLAGS"); existing != "" {
		rustflags = existing + " " + rustflags
	}

	args := cargoBuildArgs(c.Builder, c.Auditable, c.Target, c.Package)
	cmd := proc.Command(rt.Ctx, c.Cargo, args...)
	cmd.StopTimeout = c.StopTimeout
	cmd.Dir = rootAbs
	cmd.Env = replaceEnv(os.Environ(), map[string]string{
		"RUSTFLAGS":        rustflags,
		"CARGO_TARGET_DIR": genDir,
	})
	cmd.Stdout = rt.Stdout
	cmd.Stderr = rt.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("instrumented build for %s failed: %w", triple, err)
	}

	built := filepath.Join(genDir, triple, "release", binName)
	if err := runtime.CopyFile(built, outAbs, 0o755); err != nil {
		return err
	}
	notePGO(rt, fmt.Sprintf("%s: instrumented binary built on %s", triple, host))
	return nil
}

// MergeCmd merges raw LLVM profiles (*.profraw) into a single .profdata file.
type MergeCmd struct {
	RawDir       string `help:"Directory containing *.profraw files." name:"raw-dir" required:""`
	Out          string `help:"Output .profdata path." name:"out" required:""`
	Rustc        string `default:"rustc" env:"RUSTC" help:"Path to rustc executable." name:"rustc"`
	LLVMProfdata string `help:"Explicit path to llvm-profdata (default: rustc sysroot)." name:"llvm-profdata"`
}

// Run merges raw profiles atomically using llvm-profdata.
func (c *MergeCmd) Run(rt *runtime.Runtime) error {
	profraws, err := filepath.Glob(filepath.Join(c.RawDir, "*.profraw"))
	if err != nil {
		return err
	}
	if len(profraws) == 0 {
		return fmt.Errorf("no .profraw files found in %s", c.RawDir)
	}

	profBin := c.LLVMProfdata
	if profBin == "" {
		sysroot, sErr := rustcSysroot(rt, c.Rustc)
		if sErr != nil {
			return sErr
		}
		host, hErr := rustcHostTriple(rt, c.Rustc)
		if hErr != nil {
			return hErr
		}
		cand := filepath.Join(sysroot, "lib", "rustlib", host, "bin", "llvm-profdata")
		info, statErr := os.Stat(cand)
		if statErr != nil || info.IsDir() {
			return errors.New("llvm-profdata missing: rustup component add llvm-tools-preview")
		}
		profBin = cand
	}

	if err := os.MkdirAll(filepath.Dir(c.Out), 0o755); err != nil {
		return err
	}
	tmpOut := c.Out + ".tmp"
	args := append([]string{"merge", "-o", tmpOut}, profraws...)
	cmd := proc.Command(rt.Ctx, profBin, args...)
	cmd.Stdout = rt.Stdout
	cmd.Stderr = rt.Stderr
	if err := cmd.Run(); err != nil {
		_ = os.Remove(tmpOut)
		return fmt.Errorf("llvm-profdata merge failed: %w", err)
	}
	info, err := os.Stat(tmpOut)
	if err != nil || info.Size() == 0 {
		_ = os.Remove(tmpOut)
		return errors.New("llvm-profdata produced no profile output")
	}
	return os.Rename(tmpOut, c.Out)
}

// BuildCmd compiles a Rust binary with -Cprofile-use and verifies the profile matches workspace functions.
type BuildCmd struct {
	Target       string `help:"Rust target triple, optional .glibc suffix (default: host)." name:"target"`
	Package      string `help:"Cargo package name (-p)." name:"package" required:""`
	Binary       string `help:"Output binary name inside target/<triple>/release (defaults to --package)." name:"binary"`
	Profile      string `help:"Path to merged .profdata file." name:"profile" required:""`
	Out          string `help:"Destination path for optimised binary." name:"out" required:""`
	MissingLimit int    `default:"200" help:"Maximum allowed workspace functions without profile data." name:"missing-limit"`
	Match        string `help:"Substring/regex matching workspace crate names in missing-function warnings (default: --package)." name:"match"`
	Builder      string `default:"build" enum:"build,zigbuild" help:"Cargo builder (build or zigbuild)." name:"builder"`
	Auditable    bool   `help:"Invoke cargo auditable <builder> instead of cargo <builder>." name:"auditable"`
	RemapPaths   bool   `help:"Add --remap-path-prefix flags to avoid embedding local paths." name:"remap-paths"`
	Dir          string `default:"." help:"Cargo workspace directory." name:"dir"`
	TargetDir    string `env:"CARGO_TARGET_DIR" help:"Cargo target directory (default: <dir>/target)." name:"target-dir"`
	Cargo        string `default:"cargo" env:"CARGO" help:"Path to cargo executable." name:"cargo"`
	Rustc        string `default:"rustc" env:"RUSTC" help:"Path to rustc executable." name:"rustc"`

	Workload    string        `help:"Workload YAML file: a binary built for this machine must answer it." name:"workload"`
	StopTimeout time.Duration `default:"90s" help:"Wait after an interrupt before killing the workload." name:"stop-timeout"`
}

// Run builds with the profile, gates on missing-function count, and installs to --out with mode 0755 on success.
func (c *BuildCmd) Run(rt *runtime.Runtime) error {
	info, err := os.Stat(c.Profile)
	if err != nil || info.Size() == 0 {
		return fmt.Errorf("no profile at %s", c.Profile)
	}
	rootAbs, err := filepath.Abs(c.Dir)
	if err != nil {
		return err
	}
	profileAbs, err := absFrom(rootAbs, c.Profile)
	if err != nil {
		return err
	}
	outAbs, err := absFrom(rootAbs, c.Out)
	if err != nil {
		return err
	}
	targetDir := c.TargetDir
	if targetDir == "" {
		targetDir = filepath.Join(rootAbs, "target")
	}
	var host string
	if c.Target == "" || c.Workload != "" {
		if host, err = rustcHostTriple(rt, c.Rustc); err != nil {
			return err
		}
	}
	target := c.Target
	if target == "" {
		target = host
	}
	triple := stripGlibc(target)
	binName := c.Binary
	if binName == "" {
		binName = c.Package
	}
	matchPat := c.Match
	if matchPat == "" {
		matchPat = c.Package
	}
	matchRe, err := regexp.Compile("no profile data available for function .*" + regexp.QuoteMeta(matchPat))
	if err != nil {
		return err
	}

	useDir := filepath.Join(targetDir, "pgo-use")
	rustflags := fmt.Sprintf("-Cprofile-use=%s -Cllvm-args=-pgo-warn-missing-function", profileAbs)
	if c.RemapPaths {
		rustflags = buildRemapFlags(rt, rootAbs, targetDir) + " " + rustflags
	}
	if existing := gha.Lookup(rt.LookupEnv, "RUSTFLAGS"); existing != "" {
		rustflags = existing + " " + rustflags
	}

	var logBuf bytes.Buffer
	args := cargoBuildArgs(c.Builder, c.Auditable, target, c.Package)
	cmd := proc.Command(rt.Ctx, c.Cargo, args...)
	cmd.StopTimeout = c.StopTimeout
	cmd.Dir = rootAbs
	cmd.Env = replaceEnv(os.Environ(), map[string]string{
		"RUSTFLAGS":        rustflags,
		"CARGO_TARGET_DIR": useDir,
	})
	cmd.Stdout = &logBuf
	cmd.Stderr = &logBuf
	if runErr := cmd.Run(); runErr != nil {
		lines := splitLines(logBuf.String())
		for _, ln := range lines {
			if strings.HasPrefix(ln, "error") {
				_, _ = fmt.Fprintln(rt.Stderr, ln)
				break
			}
		}
		start := max(0, len(lines)-100)
		for _, ln := range lines[start:] {
			_, _ = fmt.Fprintln(rt.Stderr, ln)
		}
		return fmt.Errorf("profile-optimised build for %s failed: %w", triple, runErr)
	}

	missing := 0
	for _, ln := range splitLines(logBuf.String()) {
		if matchRe.MatchString(ln) {
			missing++
		}
	}
	notePGO(rt, fmt.Sprintf("%s: %d workspace functions without a profile (limit %d)", triple, missing, c.MissingLimit))
	if missing > c.MissingLimit {
		return fmt.Errorf("the profile does not apply to this build (%d missing > limit %d)", missing, c.MissingLimit)
	}

	built := filepath.Join(useDir, triple, "release", binName)
	// a cross build cannot run here: whoever ships it has to check it on a machine of its architecture
	if c.Workload != "" && triple == host {
		err := workloadRun{
			file: c.Workload, binary: built, dir: rootAbs, targetDir: c.TargetDir, stopTimeout: c.StopTimeout,
			out: rt.Stdout, errOut: rt.Stderr,
		}.run(rt)
		if err != nil {
			return err
		}
	}
	if err := runtime.CopyFile(built, outAbs, 0o755); err != nil {
		return err
	}
	if c.Workload != "" && triple != host {
		notePGO(rt, triple+": built with the profile, not run yet")
		return nil
	}
	notePGO(rt, fmt.Sprintf("%s: PGO", triple))
	return nil
}

// AdoptCmd replaces plain prebuilt binaries with optimised ones and warns loudly for fallbacks.
type AdoptCmd struct {
	Optimised      string  `help:"Directory containing <triple>/<name> optimised binaries." name:"optimised" required:""`
	Prebuilt       string  `help:"Directory containing <triple>/<name> plain prebuilt binaries." name:"prebuilt" required:""`
	Name           string  `help:"Binary filename." name:"name" required:""`
	Triple         string  `help:"Optional single target triple to adopt (empty = all triples under --prebuilt)." name:"triple"`
	RequireOutcome *string `help:"Require this outcome value to equal 'success' before adopting (empty fails check)." name:"require-outcome"`
}

// Run adopts optimised binaries where present/approved and warns loudly for every plain binary shipped.
// Falling back to a plain binary is never an error, and without --require-outcome neither is a missing
// plain binary (the step that should have made it may have failed softly): it warns. An error is a
// --prebuilt that is no directory or, after a successful --require-outcome, no plain binary at all (both
// are usage errors).
func (c *AdoptCmd) Run(rt *runtime.Runtime) error {
	if info, err := os.Stat(c.Prebuilt); err != nil || !info.IsDir() {
		return usageError("--prebuilt %s is not a directory", c.Prebuilt)
	}

	var triples []string
	if c.Triple != "" {
		triples = []string{c.Triple}
	} else {
		entries, err := os.ReadDir(c.Prebuilt)
		if err != nil {
			return fmt.Errorf("read --prebuilt %s: %w", c.Prebuilt, err)
		}
		for _, e := range entries {
			if e.IsDir() {
				triples = append(triples, e.Name())
			}
		}
	}

	if c.RequireOutcome != nil {
		outcome := strings.TrimSpace(*c.RequireOutcome)
		if outcome != "success" {
			disp := outcome
			if disp == "" {
				disp = "not run"
			}
			for _, triple := range triples {
				warnPGO(rt, fmt.Sprintf("%s: no optimised binary that passed the check (check: %s), the PLAIN build ships", triple, disp))
			}
			return nil
		}
	}

	if !slices.ContainsFunc(triples, func(triple string) bool {
		_, err := os.Stat(filepath.Join(c.Prebuilt, triple, c.Name))
		return err == nil
	}) {
		missing := fmt.Sprintf("no plain binary %q under --prebuilt %s", c.Name, c.Prebuilt)
		// with a required outcome the caller says the steps before worked, so the flags are wrong
		if c.RequireOutcome != nil {
			if len(triples) > 0 {
				missing += " for " + strings.Join(triples, ", ")
			}
			return usageError("%s", missing)
		}
		if len(triples) == 0 {
			warnPGO(rt, missing+", nothing to replace")
		}
		for _, triple := range triples {
			warnPGO(rt, triple+": "+missing+", nothing to replace")
		}
		return nil
	}

	for _, triple := range triples {
		dst := filepath.Join(c.Prebuilt, triple, c.Name)
		if _, err := os.Stat(dst); err != nil {
			continue
		}
		src := filepath.Join(c.Optimised, triple, c.Name)
		info, err := os.Stat(src)
		if err == nil && !info.IsDir() && info.Size() > 0 {
			if instErr := runtime.CopyFile(src, dst, 0o755); instErr != nil {
				warnPGO(rt, fmt.Sprintf("%s: failed to install optimised binary (%v), the PLAIN build ships", triple, instErr))
				continue
			}
			notePGO(rt, fmt.Sprintf("%s: ships the profile-optimised binary", triple))
		} else {
			warnPGO(rt, fmt.Sprintf("%s: no optimised binary, the PLAIN build ships", triple))
		}
	}
	return nil
}

func usageError(format string, args ...any) error {
	return &runtime.ExitError{Code: runtime.ExitUsage, Err: fmt.Errorf(format, args...)}
}

func cargoBuildArgs(builder string, auditable bool, target, pkg string) []string {
	var args []string
	if auditable {
		args = append(args, "auditable")
	}
	if builder == "" {
		builder = "build"
	}
	args = append(args, builder, "--release", "--locked", "--target", target, "-p", pkg)
	return args
}

func stripGlibc(target string) string {
	triple, _, _ := strings.Cut(target, ".")
	return triple
}

func absFrom(base, p string) (string, error) {
	if filepath.IsAbs(p) {
		return p, nil
	}
	return filepath.Abs(filepath.Join(base, p))
}

func buildRemapFlags(rt *runtime.Runtime, rootAbs, targetDir string) string {
	home := gha.Lookup(rt.LookupEnv, "HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	var parts []string
	if home != "" {
		parts = append(parts, "--remap-path-prefix="+home+"=/home")
	}
	parts = append(parts, "--remap-path-prefix="+rootAbs+"=.")
	parts = append(parts, "--remap-path-prefix="+targetDir+"=/target")
	return strings.Join(parts, " ")
}

func rustcHostTriple(rt *runtime.Runtime, rustcBin string) (string, error) {
	if rustcBin == "" {
		rustcBin = "rustc"
	}
	out, err := proc.Command(rt.Ctx, rustcBin, "-vV").Output()
	if err != nil {
		return "", fmt.Errorf("detect rust host triple: %w", err)
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), "host: "); ok {
			return strings.TrimSpace(rest), nil
		}
	}
	return "", errors.New("could not determine rust host triple")
}

func rustcSysroot(rt *runtime.Runtime, rustcBin string) (string, error) {
	if rustcBin == "" {
		rustcBin = "rustc"
	}
	out, err := proc.Command(rt.Ctx, rustcBin, "--print", "sysroot").Output()
	if err != nil {
		return "", fmt.Errorf("detect rustc sysroot: %w", err)
	}
	sysroot := strings.TrimSpace(string(out))
	if sysroot == "" {
		return "", errors.New("rustc returned empty sysroot")
	}
	return sysroot, nil
}

func replaceEnv(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if _, skip := overrides[k]; skip {
			continue
		}
		out = append(out, kv)
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}

func splitLines(s string) []string {
	var lines []string
	sc := bufio.NewScanner(strings.NewReader(s))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return lines
}

func warnPGO(rt *runtime.Runtime, msg string) {
	_, _ = fmt.Fprintf(rt.Stdout, "::warning title=PGO::%s\n", msg)
	_ = gha.AppendSummary(rt.SummaryPath(), "- WARNING: "+msg)
}

func notePGO(rt *runtime.Runtime, msg string) {
	_, _ = fmt.Fprintln(rt.Stdout, msg)
	_ = gha.AppendSummary(rt.SummaryPath(), "- "+msg)
}
