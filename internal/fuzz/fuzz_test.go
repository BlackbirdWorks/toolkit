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
	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

func writeFile(t *testing.T, root, rel, content string) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	return p
}

func writeFakeScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	testhelpers.WriteExec(t, p, "#!/usr/bin/env bash\n"+body)
	return p
}

func makeRT(outPath string) (*runtime.Runtime, *bytes.Buffer) {
	var stdout bytes.Buffer
	rt := &runtime.Runtime{
		Ctx:    context.Background(),
		Stdin:  &bytes.Buffer{},
		Stdout: &stdout,
		Stderr: &bytes.Buffer{},
		LookupEnv: func(k string) (string, bool) {
			if k == "GITHUB_OUTPUT" {
				return outPath, outPath != ""
			}
			return "", false
		},
	}
	return rt, &stdout
}

func TestDiscoverGoFuzz(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		files   map[string]string
		modules []string
		missing bool
		want    []fuzz.GoFuzzDir
		wantErr bool
	}{
		{
			name: "auto-discovers multi-module fuzz dirs skipping vendor testdata and invalid signatures",
			files: map[string]string{
				"go.mod":               "module example.com/root\n\ngo 1.24\n",
				"vendor/v/go.mod":      "module example.com/v\n",
				"testdata/td/go.mod":   "module example.com/td\n",
				"pkg/parser/p_test.go": "package parser\nimport \"testing\"\nfunc FuzzParse(f *testing.F) {}\n",
				"pkg/plain/p_test.go":  "package plain\nimport \"testing\"\nfunc TestOnly(t *testing.T) {}\n",
				"root_test.go":         "package root\nimport \"testing\"\ntype S struct{}\nfunc (S) FuzzMethod(f *testing.F) {}\nfunc FuzzRoot(f *testing.F) {}\nfunc FuzzWrong1() {}\nfunc FuzzWrong2(x int) {}\nfunc FuzzWrong3(t *testing.T) {}\nfunc FuzzWrong4(x *int) {}\n",
				"bad_test.go":          "package root\nfunc broken( {\n",
				"nested/go.mod":        "module example.com/nested\n\ngo 1.24\n",
				"nested/lex/l_test.go": "package lex\nimport \"testing\"\nfunc FuzzLex(f *testing.F) {}\n",
			},
			want: []fuzz.GoFuzzDir{
				{Module: "./", Dir: "."},
				{Module: "./", Dir: "./pkg/parser"},
				{Module: "nested/", Dir: "./lex"},
			},
		},
		{
			name: "explicit modules restricts scan",
			files: map[string]string{
				"go.mod":        "module example.com/root\n\ngo 1.24\n",
				"f/f_test.go":   "package f\nimport \"testing\"\nfunc FuzzA(f *testing.F) {}\n",
				"sub/go.mod":    "module example.com/sub\n\ngo 1.24\n",
				"sub/s_test.go": "package s\nimport \"testing\"\nfunc FuzzS(f *testing.F) {}\n",
			},
			modules: []string{"./"},
			want:    []fuzz.GoFuzzDir{{Module: "./", Dir: "./f"}},
		},
		{
			name:    "missing root dir returns error",
			missing: true,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			if tc.missing {
				dir = filepath.Join(dir, "missing")
			} else {
				for rel, content := range tc.files {
					writeFile(t, dir, rel, content)
				}
			}

			got, err := fuzz.DiscoverGoFuzz(dir, tc.modules)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestDiscoverRustFuzz(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		setup   func(t *testing.T, dir string) string
		want    []string
		wantErr bool
	}{
		{
			name: "lists sorted rs targets skipping dirs and other files",
			setup: func(t *testing.T, dir string) string {
				t.Helper()
				writeFile(t, dir, "fuzz/fuzz_targets/zeta.rs", "")
				writeFile(t, dir, "fuzz/fuzz_targets/alpha.rs", "")
				writeFile(t, dir, "fuzz/fuzz_targets/README.md", "")
				require.NoError(t, os.MkdirAll(filepath.Join(dir, "fuzz/fuzz_targets/subdir.rs"), 0o755))
				return "fuzz"
			},
			want: []string{"alpha", "zeta"},
		},
		{
			name: "missing fuzz_targets returns nil",
			setup: func(_ *testing.T, _ string) string {
				return "missing-fuzz"
			},
			want: nil,
		},
		{
			name: "non-directory fuzz_targets returns error",
			setup: func(t *testing.T, dir string) string {
				t.Helper()
				writeFile(t, dir, "bad/fuzz_targets", "not a dir")
				return "bad"
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			fuzzDir := tc.setup(t, dir)
			got, err := fuzz.DiscoverRustFuzz(dir, fuzzDir)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestListCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		files      map[string]string
		cmd        fuzz.ListCmd
		wantErr    bool
		wantJSON   string
		wantText   string
		wantOutput string
	}{
		{
			name: "go auto-detect matrix format writes GITHUB_OUTPUT",
			files: map[string]string{
				"go.mod":               "module example.com/root\n\ngo 1.24\n",
				"pkg/parser/p_test.go": "package parser\nimport \"testing\"\nfunc FuzzParse(f *testing.F) {}\n",
				"sub/go.mod":           "module example.com/sub\n\ngo 1.24\n",
				"sub/lex/l_test.go":    "package lex\nimport \"testing\"\nfunc FuzzLex(f *testing.F) {}\n",
			},
			cmd:        fuzz.ListCmd{Lang: "auto", Format: "matrix"},
			wantJSON:   `{"include":[{"module":"./","dir":"./pkg/parser"},{"module":"sub/","dir":"./lex"}]}`,
			wantOutput: "count=2\n",
		},
		{
			name: "go text format with explicit modules",
			files: map[string]string{
				"go.mod":      "module example.com/root\n\ngo 1.24\n",
				"f/f_test.go": "package f\nimport \"testing\"\nfunc FuzzA(f *testing.F) {}\n",
			},
			cmd:      fuzz.ListCmd{Lang: "go", Modules: []string{"./"}, Format: "text"},
			wantText: "./ ./f\n",
		},
		{
			name: "go matrix with zero targets outputs empty include",
			files: map[string]string{
				"go.mod": "module example.com/nf\n\ngo 1.24\n",
			},
			cmd:      fuzz.ListCmd{Lang: "go", Format: "matrix"},
			wantJSON: `{"include":[]}`,
		},
		{
			name: "rust auto-detect via Cargo.toml matrix format",
			files: map[string]string{
				"Cargo.toml":                 "[workspace]\n",
				"fuzz/fuzz_targets/zeta.rs":  "",
				"fuzz/fuzz_targets/alpha.rs": "",
			},
			cmd:      fuzz.ListCmd{Lang: "auto", Format: "matrix"},
			wantJSON: `{"include":[{"target":"alpha"},{"target":"zeta"}]}`,
		},
		{
			name: "rust auto-detect via fuzz_targets dir text format",
			files: map[string]string{
				"fuzz/fuzz_targets/alpha.rs": "",
			},
			cmd:      fuzz.ListCmd{Lang: "auto", Format: "text"},
			wantText: "alpha\n",
		},
		{
			name:    "unknown language dir returns error",
			cmd:     fuzz.ListCmd{Lang: "auto"},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			for rel, content := range tc.files {
				writeFile(t, dir, rel, content)
			}
			outPath := ""
			if tc.wantOutput != "" {
				outPath = filepath.Join(dir, "out")
			}

			rt, stdout := makeRT(outPath)
			cmd := tc.cmd
			cmd.Dir = dir
			err := cmd.Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tc.wantJSON != "" {
				assert.JSONEq(t, tc.wantJSON, stdout.String())
			}
			if tc.wantText != "" {
				assert.Equal(t, tc.wantText, stdout.String())
			}
			if tc.wantOutput != "" {
				data, readErr := os.ReadFile(outPath)
				require.NoError(t, readErr)
				assert.Contains(t, string(data), tc.wantOutput)
			}
		})
	}
}

func TestRunCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		setup         func(t *testing.T, dir string) fuzz.RunCmd
		wantErr       bool
		wantExitCode  int
		wantStdoutAll []string
	}{
		{
			name: "unknown language dir returns error",
			setup: func(_ *testing.T, dir string) fuzz.RunCmd {
				return fuzz.RunCmd{Lang: "auto", Dir: dir}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitFailure,
		},
		{
			name: "rust explicit target with seed corpus and explicit triple",
			setup: func(t *testing.T, dir string) fuzz.RunCmd {
				t.Helper()
				writeFile(t, dir, "Cargo.toml", "[workspace]\n")
				writeFile(t, dir, "fuzz/fuzz_targets/alpha.rs", "")
				writeFile(t, dir, "fuzz/corpus/alpha/seed", "hello")
				fakeCF := writeFakeScript(t, dir, "cargo-fuzz", "echo \"called: $*\"\n")
				return fuzz.RunCmd{
					Lang:        "rust",
					Target:      "alpha",
					Seconds:     "2",
					MaxLen:      128,
					ItemTimeout: 5,
					FuzzDir:     "fuzz",
					CargoFuzz:   fakeCF,
					Triple:      "x86_64-unknown-linux-gnu",
					Dir:         dir,
				}
			},
			wantStdoutAll: []string{"-> fuzzing alpha for 2s", "-max_total_time=2"},
		},
		{
			name: "rust auto-detects host triple via injected rustc",
			setup: func(t *testing.T, dir string) fuzz.RunCmd {
				t.Helper()
				writeFile(t, dir, "Cargo.toml", "[workspace]\n")
				writeFile(t, dir, "fuzz/fuzz_targets/one.rs", "")
				fakeRustc := writeFakeScript(t, dir, "rustc", "echo 'host: x86_64-unknown-linux-gnu'\n")
				fakeCF := writeFakeScript(t, dir, "cargo-fuzz", "echo ran\n")
				return fuzz.RunCmd{
					Lang:        "rust",
					Seconds:     "1",
					MaxLen:      64,
					ItemTimeout: 2,
					CargoFuzz:   fakeCF,
					Rustc:       fakeRustc,
					Dir:         dir,
				}
			},
			wantStdoutAll: []string{"-> fuzzing one for 1s"},
		},
		{
			name: "rust config precedence dict keep-dir and minimise",
			setup: func(t *testing.T, dir string) fuzz.RunCmd {
				t.Helper()
				writeFile(t, dir, "Cargo.toml", "[workspace]\n")
				writeFile(t, dir, "fuzz/fuzz_targets/flag_file.rs", "")
				writeFile(t, dir, "fuzz/corpus/flag_file/seed", "seed")
				writeFile(t, dir, "fuzz/dict/flag_file.dict", "\"k\"\n")
				cfgPath := writeFile(t, dir, "fuzz/targets.yaml", "defaults:\n  max_len: 65536\n  seconds: 300\ntargets:\n  flag_file:\n    seconds: 600\n    max_len: 4096\n")
				keepDir := filepath.Join(dir, "kept")
				writeFile(t, keepDir, "flag_file/big", "0123456789abcdef")
				writeFile(t, keepDir, "flag_file/small", "ab")
				fakeCF := writeFakeScript(t, dir, "cargo-fuzz", `
echo "ENV_TC=$RUSTUP_TOOLCHAIN ARGS: $*"
if [[ "$*" == *-merge=1* ]]; then
  merged="$7"
  src="$8"
  cp "$src"/* "$merged"/
fi
exit 0
`)
				return fuzz.RunCmd{
					Lang:         "rust",
					Target:       "flag_file",
					Config:       cfgPath,
					Seconds:      "",
					KeepDir:      keepDir,
					Minimise:     true,
					MaxKeptBytes: "4B",
					CargoFuzz:    fakeCF,
					Triple:       "x86_64-unknown-linux-gnu",
					Dir:          dir,
				}
			},
			wantStdoutAll: []string{
				"-> fuzzing flag_file for 600s (max_len 4096)",
				"-dict=",
				"flag_file.dict",
				"-> kept 1 inputs of flag_file, 2 bytes",
			},
		},
		{
			name: "rust minimise still runs on fuzz failure and returns failure",
			setup: func(t *testing.T, dir string) fuzz.RunCmd {
				t.Helper()
				writeFile(t, dir, "Cargo.toml", "[workspace]\n")
				writeFile(t, dir, "fuzz/fuzz_targets/a.rs", "")
				keepDir := filepath.Join(dir, "kept")
				writeFile(t, keepDir, "a/one", "123")
				fakeCF := writeFakeScript(t, dir, "cargo-fuzz", `
if [[ "$*" == *-merge=1* ]]; then
  cp "$8"/* "$7"/
  exit 0
fi
exit 42
`)
				return fuzz.RunCmd{
					Lang:         "rust",
					Target:       "a",
					Seconds:      "10s",
					MinSeconds:   "10s",
					MaxSeconds:   "30m",
					KeepDir:      keepDir,
					Minimise:     true,
					MaxKeptBytes: "1KiB",
					CargoFuzz:    fakeCF,
					Triple:       "x86_64-unknown-linux-gnu",
					Dir:          dir,
				}
			},
			wantErr:       true,
			wantExitCode:  runtime.ExitFailure,
			wantStdoutAll: []string{"-> kept 1 inputs of a, 3 bytes"},
		},
		{
			name: "rust out-of-bounds duration returns ExitUsage",
			setup: func(t *testing.T, dir string) fuzz.RunCmd {
				t.Helper()
				writeFile(t, dir, "Cargo.toml", "[workspace]\n")
				return fuzz.RunCmd{Lang: "rust", Seconds: "5s", MinSeconds: "10s", MaxSeconds: "30m", Dir: dir}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitUsage,
		},
		{
			name: "rust rustc missing host line returns error",
			setup: func(t *testing.T, dir string) fuzz.RunCmd {
				t.Helper()
				writeFile(t, dir, "Cargo.toml", "[workspace]\n")
				writeFile(t, dir, "fuzz/fuzz_targets/one.rs", "")
				fakeRustc := writeFakeScript(t, dir, "rustc", "echo 'no host'\n")
				return fuzz.RunCmd{Lang: "rust", Seconds: "1", Rustc: fakeRustc, Dir: dir}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitFailure,
		},
		{
			name: "rust failing rustc returns error",
			setup: func(t *testing.T, dir string) fuzz.RunCmd {
				t.Helper()
				writeFile(t, dir, "Cargo.toml", "[workspace]\n")
				writeFile(t, dir, "fuzz/fuzz_targets/one.rs", "")
				fakeRustc := writeFakeScript(t, dir, "rustc", "exit 1\n")
				return fuzz.RunCmd{Lang: "rust", Seconds: "1", Rustc: fakeRustc, Dir: dir}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitFailure,
		},
		{
			name: "rust unknown target returns error",
			setup: func(t *testing.T, dir string) fuzz.RunCmd {
				t.Helper()
				writeFile(t, dir, "Cargo.toml", "[workspace]\n")
				writeFile(t, dir, "fuzz/fuzz_targets/alpha.rs", "")
				return fuzz.RunCmd{
					Lang:    "rust",
					Target:  "missing",
					Seconds: "1",
					Triple:  "x86_64-unknown-linux-gnu",
					Dir:     dir,
				}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitFailure,
		},
		{
			name: "rust zero seconds returns ExitUsage",
			setup: func(_ *testing.T, dir string) fuzz.RunCmd {
				return fuzz.RunCmd{Lang: "rust", Seconds: "0", Dir: dir}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitUsage,
		},
		{
			name: "rust empty targets returns error",
			setup: func(t *testing.T, dir string) fuzz.RunCmd {
				t.Helper()
				writeFile(t, dir, "Cargo.toml", "[workspace]\n")
				return fuzz.RunCmd{Lang: "rust", Seconds: "1", Dir: dir}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitFailure,
		},
		{
			name: "go explicit target-dir runs fuzz target",
			setup: func(t *testing.T, dir string) fuzz.RunCmd {
				t.Helper()
				writeFile(t, dir, "go.mod", "module example.com/f\n\ngo 1.24\n")
				writeFile(t, dir, "p/p_test.go", "package p\nimport \"testing\"\nfunc FuzzOne(f *testing.F) { f.Add([]byte(\"a\")); f.Fuzz(func(t *testing.T, b []byte) {}) }\n")
				return fuzz.RunCmd{Lang: "go", Module: ".", TargetDir: "./p", FuzzTime: "1x", Dir: dir}
			},
			wantStdoutAll: []string{"FuzzOne"},
		},
		{
			name: "go auto-discovers and runs fuzz target",
			setup: func(t *testing.T, dir string) fuzz.RunCmd {
				t.Helper()
				writeFile(t, dir, "go.mod", "module example.com/gf\n\ngo 1.24\n")
				writeFile(t, dir, "f/f_test.go", "package f\nimport \"testing\"\nfunc FuzzA(f *testing.F) { f.Add(1); f.Fuzz(func(t *testing.T, x int) {}) }\n")
				return fuzz.RunCmd{Lang: "go", FuzzTime: "1x", Dir: dir}
			},
			wantStdoutAll: []string{"FuzzA"},
		},
		{
			name: "go with no fuzz targets returns error",
			setup: func(t *testing.T, dir string) fuzz.RunCmd {
				t.Helper()
				writeFile(t, dir, "go.mod", "module example.com/nf\n\ngo 1.24\n")
				writeFile(t, dir, "plain/plain_test.go", "package plain\nimport \"testing\"\nfunc TestX(t *testing.T) {}\n")
				return fuzz.RunCmd{Lang: "go", FuzzTime: "1x", Dir: dir}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitFailure,
		},
		{
			name: "go invalid target-dir returns error",
			setup: func(t *testing.T, dir string) fuzz.RunCmd {
				t.Helper()
				writeFile(t, dir, "go.mod", "module example.com/nf\n\ngo 1.24\n")
				return fuzz.RunCmd{Lang: "go", Module: ".", TargetDir: "./nope", FuzzTime: "1x", Dir: dir}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitFailure,
		},
		{
			name: "go custom go-cmd is invoked",
			setup: func(t *testing.T, dir string) fuzz.RunCmd {
				t.Helper()
				writeFile(t, dir, "go.mod", "module example.com/cf\n\ngo 1.24\n")
				writeFile(t, dir, "p/p_test.go", "package p\n")
				fakeGo := writeFakeScript(t, dir, "fake-go", "case \"$*\" in *-list*) echo FuzzCustom ;; *) echo \"custom-go-ran $*\" ;; esac\n")
				return fuzz.RunCmd{Lang: "go", Module: ".", TargetDir: "./p", FuzzTime: "1x", GoCmd: fakeGo, Dir: dir}
			},
			wantStdoutAll: []string{"FuzzCustom", "custom-go-ran"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cmd := tc.setup(t, t.TempDir())
			rt, stdout := makeRT("")
			err := cmd.Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				assert.Equal(t, tc.wantExitCode, runtime.ExitCodeOf(err))
			} else {
				require.NoError(t, err)
			}
			for _, want := range tc.wantStdoutAll {
				assert.Contains(t, stdout.String(), want)
			}
		})
	}
}

func TestRunKeptCorpusFailures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		mergeStep string
		wantErr   string
	}{
		{
			name:      "kept directory not writable",
			mergeStep: `chmod a-w "$KEPT"`,
			wantErr:   "replace kept corpus",
		},
		{
			name:      "replace fails half way keeps the old corpus",
			mergeStep: `chmod 000 "$7/new"`,
			wantErr:   "replace kept corpus",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			writeFile(t, dir, "Cargo.toml", "[workspace]\n")
			writeFile(t, dir, "fuzz/fuzz_targets/a.rs", "")
			keepDir := filepath.Join(dir, "kept")
			writeFile(t, keepDir, "a/old", "123")
			t.Cleanup(func() { _ = os.Chmod(keepDir, 0o755) })
			fakeCF := writeFakeScript(t, dir, "cargo-fuzz", "KEPT="+keepDir+`
if [[ "$*" == *-merge=1* ]]; then
  echo fresh > "$7/new"
  `+tc.mergeStep+`
fi
exit 0
`)
			cmd := fuzz.RunCmd{
				Lang: "rust", Target: "a", Seconds: "10s", MinSeconds: "10s", MaxSeconds: "30m",
				KeepDir: keepDir, Minimise: true, MaxKeptBytes: "1KiB",
				CargoFuzz: fakeCF, Triple: "x86_64-unknown-linux-gnu", Dir: dir,
			}
			rt, stdout := makeRT("")
			err := cmd.Run(rt)
			require.Error(t, err)
			assert.Equal(t, runtime.ExitFailure, runtime.ExitCodeOf(err))
			assert.Contains(t, err.Error(), tc.wantErr)
			assert.NotContains(t, stdout.String(), "-> kept")
			got, rErr := os.ReadFile(filepath.Join(keepDir, "a", "old"))
			require.NoError(t, rErr)
			assert.Equal(t, "123", string(got))
		})
	}
}

func TestCorpusMergeAndToolchainEnv(t *testing.T) {
	t.Parallel()

	t.Run("replaces only targets present in --from", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		from := filepath.Join(dir, "from")
		into := filepath.Join(dir, "into")
		writeFile(t, into, "keep_me/old", "stay")
		writeFile(t, into, "replace_me/old", "gone")
		writeFile(t, from, "replace_me/new", "fresh")

		rt, stdout := makeRT("")
		err := (&fuzz.CorpusMergeCmd{From: from, Into: into}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "updated corpus: replace_me")

		_, err = os.Stat(filepath.Join(into, "keep_me/old"))
		assert.NoError(t, err)
		_, err = os.Stat(filepath.Join(into, "replace_me/old"))
		assert.ErrorIs(t, err, os.ErrNotExist)
		got, err := os.ReadFile(filepath.Join(into, "replace_me/new"))
		require.NoError(t, err)
		assert.Equal(t, "fresh", string(got))
	})

	t.Run("respects RUSTUP_TOOLCHAIN from LookupEnv", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		writeFile(t, dir, "Cargo.toml", "[workspace]\n")
		writeFile(t, dir, "fuzz/fuzz_targets/t.rs", "")
		fakeCF := writeFakeScript(t, dir, "cargo-fuzz", "echo \"TC=$RUSTUP_TOOLCHAIN\"\n")
		rt, stdout := makeRT("")
		rt.LookupEnv = func(k string) (string, bool) {
			if k == "RUSTUP_TOOLCHAIN" {
				return "nightly-2026-01-01", true
			}
			return "", false
		}
		err := (&fuzz.RunCmd{
			Lang:      "rust",
			Target:    "t",
			Seconds:   "1",
			CargoFuzz: fakeCF,
			Triple:    "x86_64-unknown-linux-gnu",
			Dir:       dir,
		}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "TC=nightly-2026-01-01")
	})

	t.Run("go fuzz continues remaining targets after a failure", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		logFile := filepath.Join(dir, "ran.log")
		fakeGo := writeFakeScript(t, dir, "fake-go", `
for arg in "$@"; do
  if [ "$arg" = "-list" ]; then
    printf "FuzzFirst\nFuzzSecond\n"
    exit 0
  fi
done
echo "$*" >> "`+logFile+`"
case "$*" in
  *FuzzFirst*) exit 1 ;;
  *) exit 0 ;;
esac
`)
		rt, _ := makeRT("")
		err := (&fuzz.RunCmd{
			Lang:      "go",
			Module:    ".",
			TargetDir: "./pkg",
			FuzzTime:  "1s",
			GoCmd:     fakeGo,
			Dir:       dir,
		}).Run(rt)
		require.ErrorContains(t, err, "FuzzFirst")
		ran, rErr := os.ReadFile(logFile)
		require.NoError(t, rErr)
		assert.Contains(t, string(ran), "FuzzFirst")
		assert.Contains(t, string(ran), "FuzzSecond")
	})
}
