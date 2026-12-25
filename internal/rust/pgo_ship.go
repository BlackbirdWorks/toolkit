package rust

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// ShipCmd optimises the native and the cross target of a release, each on its own.
type ShipCmd struct {
	CrossRawDir  string        `help:"*.profraw files from a machine of the cross target." name:"cross-raw-dir" required:""`
	Prebuilt     string        `help:"Plain binaries as <triple>/<binary>." name:"prebuilt" required:""`
	Unchecked    string        `help:"Where the cross-built binary and its plain copy wait for a check." name:"unchecked" required:""`
	Aside        string        `help:"Where the replaced native plain binary is kept." name:"aside" required:""`
	NativeTarget string        `help:"Triple of this machine, optional .glibc suffix." name:"native-target" required:""`
	CrossTarget  string        `help:"Other triple, optional .glibc suffix." name:"cross-target" required:""`
	Package      string        `help:"Cargo package name (-p)." name:"package" required:""`
	Binary       string        `help:"Binary name (defaults to --package)." name:"binary"`
	Workload     string        `help:"Workload YAML file." name:"workload" required:""`
	Builder      string        `default:"build" enum:"build,zigbuild" help:"Cargo builder." name:"builder"`
	Auditable    bool          `help:"Invoke cargo auditable <builder>." name:"auditable"`
	RemapPaths   bool          `help:"Add --remap-path-prefix flags." name:"remap-paths"`
	MissingLimit int           `default:"200" help:"Maximum workspace functions without profile data." name:"missing-limit"`
	Match        string        `help:"Workspace crate name in missing-function warnings (default: --package)." name:"match"`
	Dir          string        `default:"." help:"Cargo workspace directory." name:"dir"`
	TargetDir    string        `env:"CARGO_TARGET_DIR" help:"Cargo target directory (default: <dir>/target)." name:"target-dir"`
	Cargo        string        `default:"cargo" env:"CARGO" help:"Path to cargo executable." name:"cargo"`
	Rustc        string        `default:"rustc" env:"RUSTC" help:"Path to rustc executable." name:"rustc"`
	LLVMProfdata string        `help:"Explicit path to llvm-profdata (default: rustc sysroot)." name:"llvm-profdata"`
	StopTimeout  time.Duration `default:"90s" help:"Wait after an interrupt before killing the workload." name:"stop-timeout"`
}

// Run optimises the native target and adopts it, then builds the cross target into --unchecked.
// A target that fails keeps its plain binary and warns; only cancellation fails the command.
func (c *ShipCmd) Run(rt *runtime.Runtime) error {
	name := c.Binary
	if name == "" {
		name = c.Package
	}
	var prebuilt, unchecked, aside, crossRaw string
	for _, p := range []struct {
		dst *string
		src string
	}{{&prebuilt, c.Prebuilt}, {&unchecked, c.Unchecked}, {&aside, c.Aside}, {&crossRaw, c.CrossRawDir}} {
		abs, err := filepath.Abs(p.src)
		if err != nil {
			return err
		}
		*p.dst = abs
	}
	work, err := os.MkdirTemp("", "pgo-ship-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()

	native, cross := stripGlibc(c.NativeTarget), stripGlibc(c.CrossTarget)

	// wrong flags fail now: falling back to plain is only for an optimisation that failed
	for _, triple := range []string{native, cross} {
		if plain := filepath.Join(prebuilt, triple, name); nonEmptyFile(plain) == "" {
			return usageError("no plain binary at %s: check --prebuilt, --binary and the target triples", plain)
		}
	}
	if _, loadErr := loadWorkload(c.Workload); loadErr != nil {
		return usageError("%w", loadErr)
	}

	// an earlier run's cross candidate must not pass for this run's
	if err = dropCandidate(prebuilt, unchecked, cross, name); err != nil {
		return err
	}

	// native
	nativeOut := filepath.Join(work, native, name)
	nativeData := filepath.Join(work, "native.profdata")
	c.attempt(rt, native, func(sub *runtime.Runtime) error {
		// the adopted binary has to run here first, so another triple is not adopted
		host, hostErr := rustcHostTriple(sub, c.Rustc)
		if hostErr != nil {
			return hostErr
		}
		if host != native {
			return fmt.Errorf(
				"--native-target %s is not this machine (%s), so the binary cannot be checked", native, host)
		}
		profileErr := (&ProfileCmd{
			Target: c.NativeTarget, Package: c.Package, Binary: name, Out: nativeData, Workload: c.Workload,
			Builder: c.Builder, Auditable: c.Auditable, RemapPaths: c.RemapPaths, Dir: c.Dir,
			TargetDir: c.TargetDir, Cargo: c.Cargo, Rustc: c.Rustc, LLVMProfdata: c.LLVMProfdata,
			StopTimeout: c.StopTimeout,
		}).Run(sub)
		if profileErr != nil {
			return profileErr
		}
		return c.build(c.NativeTarget, name, nativeData, nativeOut).Run(sub)
	})
	if nonEmptyFile(nativeOut) != "" {
		// for the numbers only: failing to keep it must not stop the adoption
		plain := filepath.Join(prebuilt, native, name)
		if copyErr := runtime.CopyFile(plain, filepath.Join(aside, native, name+"-plain"), 0o755); copyErr != nil {
			notePGO(rt, native+": the plain binary was not kept")
		}
	}
	// before the cross target starts: its failure or a time limit must not lose a finished binary
	adopt := &AdoptCmd{Optimised: work, Prebuilt: prebuilt, Name: name, Triple: native}
	if adoptErr := adopt.Run(rt); adoptErr != nil {
		return adoptErr
	}
	if ctxErr := rt.Ctx.Err(); ctxErr != nil {
		return ctxErr
	}

	// cross
	raws, err := filepath.Glob(filepath.Join(crossRaw, "*.profraw"))
	if err != nil {
		return err
	}
	if len(raws) == 0 {
		warnPGO(rt, cross+": no profile from the runner of that architecture")
		return nil
	}
	crossOut := filepath.Join(work, cross, name)
	crossData := filepath.Join(work, "cross.profdata")
	c.attempt(rt, cross, func(sub *runtime.Runtime) error {
		mergeErr := (&MergeCmd{RawDir: crossRaw, Out: crossData, Rustc: c.Rustc, LLVMProfdata: c.LLVMProfdata}).Run(sub)
		if mergeErr != nil {
			return mergeErr
		}
		return c.build(c.CrossTarget, name, crossData, crossOut).Run(sub)
	})
	if nonEmptyFile(crossOut) != "" {
		dst := filepath.Join(unchecked, cross, name)
		if err = runtime.CopyFile(crossOut, dst, 0o755); err != nil {
			warnPGO(rt, fmt.Sprintf("%s: the optimised binary was not kept for its check (%v)", cross, err))
		} else if err = runtime.CopyFile(filepath.Join(prebuilt, cross, name), dst+"-plain", 0o755); err != nil {
			// for the numbers of measure; it never ships from here
			notePGO(rt, fmt.Sprintf("%s: the plain binary was not kept beside the optimised one (%v)", cross, err))
		}
	}
	return rt.Ctx.Err()
}

// dropCandidate removes the binaries an earlier run left in unchecked for the cross target.
func dropCandidate(prebuilt, unchecked, cross, name string) error {
	// the same directory holds the plain binaries that ship
	a, aErr := os.Stat(prebuilt)
	b, bErr := os.Stat(unchecked)
	if aErr == nil && bErr == nil && os.SameFile(a, b) {
		return usageError("--unchecked is --prebuilt: the candidate needs a directory of its own")
	}
	dst := filepath.Join(unchecked, cross, name)
	for _, p := range []string{dst, dst + "-plain"} {
		// a failed removal matters only if a binary is left to be taken for this run's
		if err := os.Remove(p); err != nil && nonEmptyFile(p) != "" {
			return fmt.Errorf("remove the earlier candidate: %w", err)
		}
	}
	return nil
}

func (c *ShipCmd) build(target, name, profile, out string) *BuildCmd {
	return &BuildCmd{
		Target: target, Package: c.Package, Binary: name, Profile: profile, Out: out,
		MissingLimit: c.MissingLimit, Match: c.Match, Builder: c.Builder, Auditable: c.Auditable,
		RemapPaths: c.RemapPaths, Dir: c.Dir, TargetDir: c.TargetDir, Cargo: c.Cargo, Rustc: c.Rustc,
		Workload: c.Workload, StopTimeout: c.StopTimeout,
	}
}

// attempt runs one target's optimisation and turns its failure into a warning with the first error line.
func (c *ShipCmd) attempt(rt *runtime.Runtime, triple string, fn func(*runtime.Runtime) error) {
	log := &lockedBuffer{}
	sub := *rt
	sub.Stdout = io.MultiWriter(rt.Stdout, log)
	sub.Stderr = io.MultiWriter(rt.Stderr, log)
	if err := fn(&sub); err != nil {
		// the command's own reason comes before ours, which is only "exit status N"
		reason := why(log.String())
		if reason == "" {
			reason = err.Error()
		}
		_, _ = fmt.Fprintln(sub.Stderr, err)
		warnPGO(rt, fmt.Sprintf("%s: the profile-optimised build failed: %s", triple, reason))
	}
}

// why is the first error line of log, else its last non-empty line, else "".
func why(log string) string {
	errLine := regexp.MustCompile(`^(error|::error::)`)
	last := ""
	for _, ln := range splitLines(log) {
		if errLine.MatchString(ln) {
			return strings.TrimPrefix(ln, "::error::")
		}
		if strings.TrimSpace(ln) != "" {
			last = ln
		}
	}
	return last
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
