package rust_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/rust"
)

func TestPGO_ExtraPaths(t *testing.T) {

	t.Run("instrument errors on bad rustc and failing cargo", func(t *testing.T) {
		dir := t.TempDir()
		badRustc := writeExec(t, filepath.Join(dir, "rustc-bad"), "echo nope\n")
		rt, _, _ := makeRT("")
		err := (&rust.InstrumentCmd{
			Target:  "x86_64-unknown-linux-gnu",
			Package: "app",
			Out:     "out/app",
			Dir:     dir,
			Rustc:   badRustc,
		}).Run(rt)
		require.ErrorContains(t, err, "host triple")

		goodRustc := writeExec(t, filepath.Join(dir, "rustc-ok"), "echo 'host: x86_64-unknown-linux-gnu'\n")
		failCargo := writeExec(t, filepath.Join(dir, "cargo-fail"), "exit 1\n")
		err = (&rust.InstrumentCmd{
			Target:  "x86_64-unknown-linux-gnu",
			Package: "app",
			Out:     "out/app",
			Dir:     dir,
			Rustc:   goodRustc,
			Cargo:   failCargo,
		}).Run(rt)
		require.ErrorContains(t, err, "instrumented build")
	})

	t.Run("merge explicit llvm-profdata empty output and failure", func(t *testing.T) {
		dir := t.TempDir()
		rawDir := filepath.Join(dir, "raw")
		require.NoError(t, os.MkdirAll(rawDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(rawDir, "a.profraw"), []byte("x"), 0o600))

		failProf := writeExec(t, filepath.Join(dir, "prof-fail"), "exit 1\n")
		rt, _, _ := makeRT("")
		err := (&rust.MergeCmd{RawDir: rawDir, Out: filepath.Join(dir, "p.profdata"), LLVMProfdata: failProf}).Run(rt)
		require.ErrorContains(t, err, "llvm-profdata merge failed")

		emptyProf := writeExec(t, filepath.Join(dir, "prof-empty"), ": > \"$3\"\n")
		err = (&rust.MergeCmd{RawDir: rawDir, Out: filepath.Join(dir, "p.profdata"), LLVMProfdata: emptyProf}).Run(rt)
		require.ErrorContains(t, err, "no profile output")
	})

	t.Run("build errors on missing profile and compile failure", func(t *testing.T) {
		dir := t.TempDir()
		rt, _, stderr := makeRT("")
		err := (&rust.BuildCmd{
			Target:  "x86_64-unknown-linux-gnu",
			Package: "app",
			Profile: filepath.Join(dir, "missing.profdata"),
			Out:     "out/app",
			Dir:     dir,
		}).Run(rt)
		require.ErrorContains(t, err, "no profile at")

		prof := filepath.Join(dir, "p.profdata")
		require.NoError(t, os.WriteFile(prof, []byte("data"), 0o600))
		failCargo := writeExec(
			t,
			filepath.Join(dir, "cargo-err"),
			"echo 'error[E0001]: broken' >&2\necho 'line2' >&2\nexit 1\n",
		)
		err = (&rust.BuildCmd{
			Target:     "x86_64-unknown-linux-gnu",
			Package:    "app",
			Profile:    prof,
			Out:        "out/app",
			Dir:        dir,
			Cargo:      failCargo,
			RemapPaths: true,
		}).Run(rt)
		require.ErrorContains(t, err, "profile-optimised build")
		assert.Contains(t, stderr.String(), "error[E0001]: broken")
	})

	t.Run("adopt handles missing prebuilt dir and success outcome", func(t *testing.T) {
		dir := t.TempDir()
		rt, stdout, _ := makeRT("")
		err := (&rust.AdoptCmd{Optimised: dir, Prebuilt: filepath.Join(dir, "nope"), Name: "app"}).Run(rt)
		require.ErrorContains(t, err, "--prebuilt")

		pre := filepath.Join(dir, "pre")
		opt := filepath.Join(dir, "opt")
		require.NoError(t, os.MkdirAll(filepath.Join(pre, "t1"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(opt, "t1"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(pre, "t1/app"), []byte("plain"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(opt, "t1/app"), []byte("fast"), 0o644))
		ok := "success"
		err = (&rust.AdoptCmd{Optimised: opt, Prebuilt: pre, Name: "app", RequireOutcome: &ok}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "ships the profile-optimised binary")
	})

	t.Run("rust coverage merge and fuzz run wrappers delegate", func(t *testing.T) {
		dir := t.TempDir()
		in := filepath.Join(dir, "a.info")
		out := filepath.Join(dir, "merged.info")
		require.NoError(t, os.WriteFile(in, []byte("SF:src/lib.rs\nDA:1,1\nend_of_record\n"), 0o600))
		rt, _, _ := makeRT("")
		mc := &rust.CoverageMergeCmd{}
		mc.Profiles = []string{in}
		mc.Output = out
		require.NoError(t, mc.Run(rt))
		_, err := os.Stat(out)
		assert.NoError(t, err)

		fr := &rust.FuzzRunCmd{}
		fr.Dir = dir
		fr.Target = "missing"
		require.Error(t, fr.Run(rt))
	})

	t.Run("RUSTFLAGS env, missing built binary, sysroot errors, and adopt fallbacks", func(t *testing.T) {
		dir := t.TempDir()
		rt, stdout, _ := makeRT("")
		rt.LookupEnv = func(k string) (string, bool) {
			switch k {
			case "RUSTFLAGS":
				return "-Ctarget-cpu=native", true
			case "HOME":
				return dir, true
			default:
				return "", false
			}
		}

		goodRustc := writeExec(t, filepath.Join(dir, "rustc-good"), "echo 'host: x86_64-unknown-linux-gnu'\n")
		emptyRustc := writeExec(t, filepath.Join(dir, "rustc-empty"), "echo ''\n")
		failRustc := writeExec(t, filepath.Join(dir, "rustc-fail"), "exit 1\n")
		noopCargo := writeExec(t, filepath.Join(dir, "cargo-noop"), "exit 0\n")

		require.Error(t, (&rust.InstrumentCmd{
			Target: "x86_64-unknown-linux-gnu", Package: "app", Out: "out/app",
			Dir: dir, RemapPaths: true, Rustc: goodRustc, Cargo: noopCargo,
		}).Run(rt))
		require.ErrorContains(t, (&rust.InstrumentCmd{
			Target: "x86_64-unknown-linux-gnu", Package: "app", Out: "out/app",
			Dir: dir, Rustc: failRustc, Cargo: noopCargo,
		}).Run(rt), "detect rust host triple")

		rawDir := filepath.Join(dir, "raw")
		require.NoError(t, os.MkdirAll(rawDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(rawDir, "a.profraw"), []byte("r"), 0o600))
		require.ErrorContains(
			t,
			(&rust.MergeCmd{RawDir: rawDir, Out: filepath.Join(dir, "p.profdata"), Rustc: failRustc}).Run(rt),
			"detect rustc sysroot",
		)
		require.ErrorContains(
			t,
			(&rust.MergeCmd{RawDir: rawDir, Out: filepath.Join(dir, "p.profdata"), Rustc: emptyRustc}).Run(rt),
			"empty sysroot",
		)
		require.ErrorContains(
			t,
			(&rust.MergeCmd{RawDir: rawDir, Out: filepath.Join(dir, "p.profdata"), Rustc: goodRustc}).Run(rt),
			"llvm-tools-preview",
		)

		prof := filepath.Join(dir, "p.profdata")
		require.NoError(t, os.WriteFile(prof, []byte("d"), 0o600))
		require.Error(t, (&rust.BuildCmd{
			Target: "x86_64-unknown-linux-gnu", Package: "app", Profile: prof, Out: "out/app",
			Dir: dir, Cargo: noopCargo,
		}).Run(rt))

		// Adopt: missing dst skipped, directory src warns plain ships, and unwritable dst warns plain ships.
		pre := filepath.Join(dir, "pre")
		opt := filepath.Join(dir, "opt")
		require.NoError(t, os.MkdirAll(filepath.Join(pre, "skip"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(pre, "dirsrc"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(pre, "dirsrc/app"), []byte("plain"), 0o644))
		require.NoError(t, os.MkdirAll(filepath.Join(opt, "dirsrc/app"), 0o755))
		require.NoError(t, (&rust.AdoptCmd{Optimised: opt, Prebuilt: pre, Name: "app"}).Run(rt))
		assert.Contains(t, stdout.String(), "dirsrc: no optimised binary")
	})
}
