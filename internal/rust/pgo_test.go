package rust_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/rust"
)

func makeRT(sumPath string) (*runtime.Runtime, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	rt := &runtime.Runtime{
		Ctx:    context.Background(),
		Stdin:  &bytes.Buffer{},
		Stdout: &stdout,
		Stderr: &stderr,
		LookupEnv: func(k string) (string, bool) {
			if k == "GITHUB_STEP_SUMMARY" {
				return sumPath, sumPath != ""
			}
			return "", false
		},
	}
	return rt, &stdout, &stderr
}

func writeExec(t *testing.T, p, body string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte("#!/usr/bin/env bash\n"+body), 0o755))
	return p
}

func TestPGOCommands(t *testing.T) {
	t.Parallel()

	t.Run("instrument and merge with fake cargo rustc llvm-profdata", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		sysroot := filepath.Join(dir, "sysroot")
		fakeRustc := writeExec(t, filepath.Join(dir, "bin/rustc"), "if [[ \"$1\" == --print ]]; then echo "+sysroot+"; else echo 'host: x86_64-unknown-linux-gnu'; fi\n")
		fakeCargo := writeExec(t, filepath.Join(dir, "bin/cargo"), `
mkdir -p "$CARGO_TARGET_DIR/x86_64-unknown-linux-gnu/release"
echo gen > "$CARGO_TARGET_DIR/x86_64-unknown-linux-gnu/release/app"
`)
		outBin := filepath.Join(dir, "out/app-gen")
		rt, stdout, _ := makeRT(filepath.Join(dir, "sum.md"))
		err := (&rust.InstrumentCmd{
			Target:     "x86_64-unknown-linux-gnu.2.36",
			Package:    "app",
			Out:        outBin,
			Builder:    "zigbuild",
			Auditable:  true,
			RemapPaths: true,
			Dir:        dir,
			Cargo:      fakeCargo,
			Rustc:      fakeRustc,
		}).Run(rt)
		require.NoError(t, err)
		info, sErr := os.Stat(outBin)
		require.NoError(t, sErr)
		assert.NotZero(t, info.Mode()&0o111)
		assert.Contains(t, stdout.String(), "instrumented binary built")

		rawDir := filepath.Join(dir, "raw")
		require.NoError(t, os.MkdirAll(rawDir, 0o755))
		// Missing llvm-profdata yields actionable message.
		err = (&rust.MergeCmd{RawDir: rawDir, Out: filepath.Join(dir, "p.profdata"), Rustc: fakeRustc}).Run(rt)
		require.Error(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(rawDir, "a.profraw"), []byte("raw"), 0o600))
		err = (&rust.MergeCmd{RawDir: rawDir, Out: filepath.Join(dir, "p.profdata"), Rustc: fakeRustc}).Run(rt)
		require.ErrorContains(t, err, "llvm-tools-preview")

		writeExec(t, filepath.Join(sysroot, "lib/rustlib/x86_64-unknown-linux-gnu/bin/llvm-profdata"), "echo merged > \"$3\"\n")
		profOut := filepath.Join(dir, "p.profdata")
		err = (&rust.MergeCmd{RawDir: rawDir, Out: profOut, Rustc: fakeRustc}).Run(rt)
		require.NoError(t, err)
		data, rErr := os.ReadFile(profOut)
		require.NoError(t, rErr)
		assert.Contains(t, string(data), "merged")
	})

	t.Run("build gates on missing-function limit and reports compile errors", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		prof := filepath.Join(dir, "p.profdata")
		require.NoError(t, os.WriteFile(prof, []byte("data"), 0o600))
		fakeCargo := writeExec(t, filepath.Join(dir, "bin/cargo"), `
mkdir -p "$CARGO_TARGET_DIR/aarch64-unknown-linux-gnu/release"
echo fast > "$CARGO_TARGET_DIR/aarch64-unknown-linux-gnu/release/app"
for ((i = 0; i < ${FAKE_MISSING:-0}; i++)); do
  echo "warning: app.1-cgu.0: no profile data available for function _RNvC3app4f$i Hash = 1" >&2
done
exit ${FAKE_RC:-0}
`)
		// Matching profile succeeds.
		rt, stdout, _ := makeRT("")
		outOK := filepath.Join(dir, "ok/app")
		err := (&rust.BuildCmd{
			Target:       "aarch64-unknown-linux-gnu.2.36",
			Package:      "app",
			Profile:      prof,
			Out:          outOK,
			MissingLimit: 200,
			Cargo:        fakeCargo,
			Dir:          dir,
		}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "0 workspace functions without a profile (limit 200)")
		_, sErr := os.Stat(outOK)
		assert.NoError(t, sErr)

		// Mismatched profile fails without writing output.
		fakeCargoBad := writeExec(t, filepath.Join(dir, "bin/cargo-bad"), `
mkdir -p "$CARGO_TARGET_DIR/aarch64-unknown-linux-gnu/release"
echo fast > "$CARGO_TARGET_DIR/aarch64-unknown-linux-gnu/release/app"
for ((i = 0; i < 5; i++)); do
  echo "warning: app.1-cgu.0: no profile data available for function _RNvC3app4f$i Hash = 1" >&2
done
`)
		outBad := filepath.Join(dir, "bad/app")
		err = (&rust.BuildCmd{
			Target:       "aarch64-unknown-linux-gnu.2.36",
			Package:      "app",
			Profile:      prof,
			Out:          outBad,
			MissingLimit: 2,
			Cargo:        fakeCargoBad,
			Dir:          dir,
		}).Run(rt)
		require.ErrorContains(t, err, "does not apply")
		_, sErr = os.Stat(outBad)
		assert.ErrorIs(t, sErr, os.ErrNotExist)
	})

	t.Run("adopt and require-outcome match semaffore semantics", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		pre := filepath.Join(dir, "pre")
		opt := filepath.Join(dir, "opt")
		require.NoError(t, os.MkdirAll(filepath.Join(pre, "a"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(pre, "b"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(opt, "a"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(pre, "a/app"), []byte("plain"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(pre, "b/app"), []byte("plain"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(opt, "a/app"), []byte("fast"), 0o644))

		sumPath := filepath.Join(dir, "sum.md")
		rt, stdout, _ := makeRT(sumPath)
		err := (&rust.AdoptCmd{Optimised: opt, Prebuilt: pre, Name: "app"}).Run(rt)
		require.NoError(t, err)
		gotA, _ := os.ReadFile(filepath.Join(pre, "a/app"))
		gotB, _ := os.ReadFile(filepath.Join(pre, "b/app"))
		assert.Equal(t, "fast", string(gotA))
		assert.Equal(t, "plain", string(gotB))
		infoA, _ := os.Stat(filepath.Join(pre, "a/app"))
		assert.NotZero(t, infoA.Mode()&0o111)
		assert.Contains(t, stdout.String(), "::warning title=PGO::b: no optimised binary, the PLAIN build ships")

		// Empty require-outcome leaves target plain and touches no other triple.
		require.NoError(t, os.WriteFile(filepath.Join(pre, "a/app"), []byte("untouched"), 0o644))
		require.NoError(t, os.MkdirAll(filepath.Join(opt, "b"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(opt, "b/app"), []byte("fast-b"), 0o644))
		empty := ""
		rt2, stdout2, _ := makeRT("")
		err = (&rust.AdoptCmd{Optimised: opt, Prebuilt: pre, Name: "app", Triple: "b", RequireOutcome: &empty}).Run(rt2)
		require.NoError(t, err)
		gotA2, _ := os.ReadFile(filepath.Join(pre, "a/app"))
		gotB2, _ := os.ReadFile(filepath.Join(pre, "b/app"))
		assert.Equal(t, "untouched", string(gotA2))
		assert.Equal(t, "plain", string(gotB2))
		assert.Contains(t, stdout2.String(), "check: not run")
	})

	t.Run("rust fuzz and coverage wrappers delegate cleanly", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "fuzz/fuzz_targets"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "fuzz/fuzz_targets/alpha.rs"), nil, 0o600))
		rt, stdout, _ := makeRT("")
		fl := &rust.RustFuzzListCmd{}
		fl.Dir = dir
		fl.Format = "text"
		require.NoError(t, fl.Run(rt))
		assert.Contains(t, stdout.String(), "alpha")

		lcovPath := filepath.Join(dir, "cov.info")
		require.NoError(t, os.WriteFile(lcovPath, []byte("SF:crates/a/src/lib.rs\nDA:1,1\nend_of_record\n"), 0o600))
		rt2, stdout2, _ := makeRT("")
		rc := &rust.RustCoverageReportCmd{}
		rc.Profiles = []string{lcovPath}
		rc.Root = dir
		require.NoError(t, rc.Run(rt2))
		assert.Contains(t, stdout2.String(), "100.0%")
	})
}
