package fuzz_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/fuzz"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func TestCorpusMergeAndConfig_ExtraPaths(t *testing.T) {
	t.Parallel()

	t.Run("missing from dir is a no-op", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		rt := &runtime.Runtime{
			Ctx:       context.Background(),
			Stdin:     &bytes.Buffer{},
			Stdout:    &bytes.Buffer{},
			Stderr:    &bytes.Buffer{},
			LookupEnv: func(string) (string, bool) { return "", false },
		}
		err := (&fuzz.CorpusMergeCmd{
			From: filepath.Join(dir, "absent"),
			Into: filepath.Join(dir, "into"),
		}).Run(rt)
		require.NoError(t, err)
	})

	t.Run("replaces matching target dirs and skips regular files", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		from := filepath.Join(dir, "from")
		into := filepath.Join(dir, "into")
		require.NoError(t, os.MkdirAll(filepath.Join(from, "t1"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(from, "ignored.txt"), []byte("x"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(from, "t1/seed1"), []byte("new"), 0o600))
		require.NoError(t, os.MkdirAll(filepath.Join(into, "t1"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(into, "t2"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(into, "t1/old"), []byte("old"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(into, "t2/keep"), []byte("keep"), 0o600))

		var stdout bytes.Buffer
		rt := &runtime.Runtime{
			Ctx:       context.Background(),
			Stdin:     &bytes.Buffer{},
			Stdout:    &stdout,
			Stderr:    &bytes.Buffer{},
			LookupEnv: func(string) (string, bool) { return "", false },
		}
		require.NoError(t, (&fuzz.CorpusMergeCmd{From: from, Into: into}).Run(rt))
		assert.Contains(t, stdout.String(), "updated corpus: t1")
		_, err := os.Stat(filepath.Join(into, "t1/old"))
		assert.ErrorIs(t, err, os.ErrNotExist)
		got, err := os.ReadFile(filepath.Join(into, "t1/seed1"))
		require.NoError(t, err)
		assert.Equal(t, "new", string(got))
		gotKeep, err := os.ReadFile(filepath.Join(into, "t2/keep"))
		require.NoError(t, err)
		assert.Equal(t, "keep", string(gotKeep))
	})

	t.Run("run with bad config, duration units, and byte size pruning", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		rt := &runtime.Runtime{
			Ctx:       context.Background(),
			Stdin:     &bytes.Buffer{},
			Stdout:    &bytes.Buffer{},
			Stderr:    &bytes.Buffer{},
			LookupEnv: func(string) (string, bool) { return "", false },
		}
		require.ErrorContains(t, (&fuzz.RunCmd{
			Dir: dir, Lang: "rust", Target: "a", Config: filepath.Join(dir, "nope.yml"),
		}).Run(rt), "read fuzz config")

		badCfg := filepath.Join(dir, "bad.yml")
		require.NoError(t, os.WriteFile(badCfg, []byte("defaults: [invalid"), 0o600))
		require.ErrorContains(t, (&fuzz.RunCmd{
			Dir: dir, Lang: "rust", Target: "a", Config: badCfg,
		}).Run(rt), "parse fuzz config")

		require.Error(t, (&fuzz.RunCmd{
			Dir: dir, Lang: "rust", Target: "a", Seconds: "bad-dur",
		}).Run(rt))

		require.Error(t, (&fuzz.RunCmd{
			Dir: dir, Lang: "rust", Target: "a", Seconds: "1m", MaxKeptBytes: "not-a-size",
		}).Run(rt))

		require.Error(t, (&fuzz.RunCmd{
			Dir: dir, Lang: "rust", Target: "a", Seconds: "5s", MinSeconds: "10s",
		}).Run(rt))

		require.Error(t, (&fuzz.RunCmd{
			Dir: dir, Lang: "rust", Target: "a", Seconds: "30m", MaxSeconds: "5m",
		}).Run(rt))

		for _, sz := range []string{"512", "1KiB", "1MiB", "1GiB", "1KB", "1MB", "1GB"} {
			err := (&fuzz.RunCmd{
				Dir: dir, Lang: "rust", Target: "a", Seconds: "2m", MaxKeptBytes: sz,
			}).Run(rt)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "invalid byte size")
		}
		for _, dur := range []string{"0", "0s", "999999999999999999999s"} {
			require.Error(t, (&fuzz.RunCmd{
				Dir: dir, Lang: "rust", Target: "a", Seconds: dur,
			}).Run(rt))
		}
		require.Error(t, (&fuzz.RunCmd{
			Dir: dir, Lang: "rust", Target: "a", Seconds: "abc", MinSeconds: "10s",
		}).Run(rt))
	})

	t.Run("corpus merge errors when into is a regular file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		blocker := filepath.Join(dir, "blocker")
		require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o600))
		rt := &runtime.Runtime{
			Ctx:       context.Background(),
			Stdin:     &bytes.Buffer{},
			Stdout:    &bytes.Buffer{},
			Stderr:    &bytes.Buffer{},
			LookupEnv: func(string) (string, bool) { return "", false },
		}
		require.ErrorContains(t, (&fuzz.CorpusMergeCmd{From: dir, Into: blocker}).Run(rt), "create --into")
		require.ErrorContains(t, (&fuzz.CorpusMergeCmd{From: blocker, Into: filepath.Join(dir, "into2")}).Run(rt), "read --from")
	})

	t.Run("rust fuzz run minimises and prunes largest kept files", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "fuzz/fuzz_targets"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "fuzz/corpus/alpha"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "fuzz/dict"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "fuzz/fuzz_targets/alpha.rs"), nil, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "fuzz/dict/alpha.dict"), []byte("k\n"), 0o600))

		keepDir := filepath.Join(dir, "kept")
		require.NoError(t, os.MkdirAll(filepath.Join(keepDir, "alpha"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(keepDir, "alpha/big"), make([]byte, 200), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(keepDir, "alpha/small"), make([]byte, 10), 0o600))

		fakeRustc := filepath.Join(dir, "rustc")
		require.NoError(t, os.WriteFile(fakeRustc, []byte("#!/usr/bin/env bash\necho 'host: x86_64-unknown-linux-gnu'\n"), 0o755))
		fakeCargoFuzz := filepath.Join(dir, "cargo-fuzz")
		require.NoError(t, os.WriteFile(fakeCargoFuzz, []byte(`#!/usr/bin/env bash
for arg in "$@"; do
  if [[ "$arg" == "-merge=1" ]]; then
    mkdir -p "$7"
    cp "$8"/* "$7"/ 2>/dev/null || true
    exit 0
  fi
done
exit 0
`), 0o755))

		var stdout bytes.Buffer
		rt := &runtime.Runtime{
			Ctx:       context.Background(),
			Stdin:     &bytes.Buffer{},
			Stdout:    &stdout,
			Stderr:    &bytes.Buffer{},
			LookupEnv: func(string) (string, bool) { return "", false },
		}
		err := (&fuzz.RunCmd{
			Dir:          dir,
			Lang:         "rust",
			Target:       "alpha",
			Seconds:      "10s",
			KeepDir:      keepDir,
			Minimise:     true,
			MaxKeptBytes: "50B",
			CargoFuzz:    fakeCargoFuzz,
			Rustc:        fakeRustc,
		}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "kept 1 inputs")
		_, sErr := os.Stat(filepath.Join(keepDir, "alpha/big"))
		assert.ErrorIs(t, sErr, os.ErrNotExist)
		_, sErr = os.Stat(filepath.Join(keepDir, "alpha/small"))
		assert.NoError(t, sErr)

		// Even when fuzz run exits non-zero, minimise still runs and fuzz error is preserved.
		failCargoFuzz := filepath.Join(dir, "cargo-fuzz-fail")
		require.NoError(t, os.WriteFile(failCargoFuzz, []byte(`#!/usr/bin/env bash
for arg in "$@"; do
  if [[ "$arg" == "-merge=1" ]]; then
    mkdir -p "$7"
    cp "$8"/* "$7"/ 2>/dev/null || true
    exit 0
  fi
done
exit 77
`), 0o755))
		err = (&fuzz.RunCmd{
			Dir:          dir,
			Lang:         "rust",
			Target:       "alpha",
			Seconds:      "10s",
			KeepDir:      keepDir,
			Minimise:     true,
			MaxKeptBytes: "50B",
			CargoFuzz:    failCargoFuzz,
			Rustc:        fakeRustc,
		}).Run(rt)
		require.Error(t, err)

		// Go list skips non-testing.F functions (isTestingFFunc coverage).
		goDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(goDir, "go.mod"), []byte("module example.com/f\n\ngo 1.24\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(goDir, "f_test.go"), []byte("package f\nimport \"testing\"\nfunc FuzzNotA(x int) {}\nfunc FuzzNotB(x *testing.T) {}\nfunc FuzzOK(f *testing.F) {}\n"), 0o600))
		var gOut bytes.Buffer
		rtGo := &runtime.Runtime{Ctx: context.Background(), Stdin: &bytes.Buffer{}, Stdout: &gOut, Stderr: &bytes.Buffer{}, LookupEnv: func(string) (string, bool) { return "", false }}
		require.NoError(t, (&fuzz.ListCmd{Dir: goDir, Lang: "go", Format: "text"}).Run(rtGo))
		assert.Contains(t, gOut.String(), ".")

		// Config defaults and per-target precedence with empty --seconds.
		cfgPath := filepath.Join(dir, "targets.yaml")
		require.NoError(t, os.WriteFile(cfgPath, []byte("defaults:\n  max_len: 1024\n  seconds: 45\ntargets:\n  alpha:\n    seconds: 90\n"), 0o600))
		okFuzz := filepath.Join(dir, "cargo-fuzz-ok")
		require.NoError(t, os.WriteFile(okFuzz, []byte("#!/usr/bin/env bash\nexit 0\n"), 0o755))
		var cfgOut bytes.Buffer
		rtCfg := &runtime.Runtime{
			Ctx:       context.Background(),
			Stdin:     &bytes.Buffer{},
			Stdout:    &cfgOut,
			Stderr:    &bytes.Buffer{},
			LookupEnv: func(k string) (string, bool) { return "nightly-2026-01-01", k == "RUSTUP_TOOLCHAIN" },
		}
		require.NoError(t, (&fuzz.RunCmd{
			Dir:       dir,
			Lang:      "rust",
			Target:    "alpha",
			Config:    cfgPath,
			KeepDir:   keepDir,
			CargoFuzz: okFuzz,
			Rustc:     fakeRustc,
		}).Run(rtCfg))
		assert.Contains(t, cfgOut.String(), "fuzzing alpha for 90s (max_len 1024)")
	})
}
