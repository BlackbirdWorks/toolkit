package cli_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/cli"
	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("write failed")
}

func TestCLI(t *testing.T) {
	t.Parallel()

	noEnv := func(string) (string, bool) { return "", false }
	fullBuild := cli.BuildInfo{Version: "1.2.3", Commit: "abc123", Date: "2026-12-23"}

	tests := []struct {
		name          string
		ctx           context.Context
		args          []string
		stdin         io.Reader
		failStdout    bool
		nilStreams    bool
		lookupEnv     gha.LookupFunc
		build         cli.BuildInfo
		wantCode      int
		wantStdoutAll []string
		wantStderrAll []string
		wantEmptyErr  bool
	}{
		{
			name:          "empty args prints usage",
			ctx:           context.Background(),
			build:         fullBuild,
			wantCode:      runtime.ExitOK,
			wantStdoutAll: []string{"ci-ok", "coverage", "release"},
		},
		{
			name:       "empty args with failing writer returns failure",
			ctx:        context.Background(),
			failStdout: true,
			build:      fullBuild,
			wantCode:   runtime.ExitFailure,
		},
		{
			name:          "version flag prints full build metadata",
			ctx:           context.Background(),
			args:          []string{"--version"},
			build:         fullBuild,
			wantCode:      runtime.ExitOK,
			wantStdoutAll: []string{"toolkit 1.2.3 (commit abc123, built 2026-12-23)\n"},
		},
		{
			name:          "short version flag with empty build prints dev",
			ctx:           context.Background(),
			args:          []string{"-v"},
			wantCode:      runtime.ExitOK,
			wantStdoutAll: []string{"toolkit dev\n"},
		},
		{
			name:          "version flag with version and commit only",
			ctx:           context.Background(),
			args:          []string{"--version"},
			build:         cli.BuildInfo{Version: "2.0.0", Commit: "deadbeef"},
			wantCode:      runtime.ExitOK,
			wantStdoutAll: []string{"toolkit 2.0.0 (commit deadbeef)\n"},
		},
		{
			name:          "version flag with date only",
			ctx:           context.Background(),
			args:          []string{"--version"},
			build:         cli.BuildInfo{Date: "2026-12-23"},
			wantCode:      runtime.ExitOK,
			wantStdoutAll: []string{"toolkit dev (built 2026-12-23)\n"},
		},
		{
			name:       "version flag with failing writer returns ExitUsage",
			ctx:        context.Background(),
			args:       []string{"--version"},
			failStdout: true,
			wantCode:   runtime.ExitUsage,
		},
		{
			name:          "root help flag prints usage",
			ctx:           context.Background(),
			args:          []string{"--help"},
			build:         fullBuild,
			wantCode:      runtime.ExitOK,
			wantStdoutAll: []string{"Usage: toolkit"},
		},
		{
			name:          "subcommand help flag prints subcommand usage",
			ctx:           context.Background(),
			args:          []string{"ci-ok", "--help"},
			wantCode:      runtime.ExitOK,
			wantStdoutAll: []string{"--needs"},
		},
		{
			name:       "help flag with failing writer returns ExitUsage",
			ctx:        context.Background(),
			args:       []string{"--help"},
			failStdout: true,
			wantCode:   runtime.ExitUsage,
		},
		{
			name:          "unknown flag returns ExitUsage",
			ctx:           context.Background(),
			args:          []string{"ci-ok", "--nope"},
			wantCode:      runtime.ExitUsage,
			wantStderrAll: []string{"unknown flag"},
		},
		{
			name:          "dispatches ci-ok subcommand",
			ctx:           context.Background(),
			args:          []string{"ci-ok", "--needs", `{"build":{"result":"success"}}`},
			lookupEnv:     noEnv,
			build:         fullBuild,
			wantCode:      runtime.ExitOK,
			wantStdoutAll: []string{"build: success\n"},
		},
		{
			name: "dispatches dependabot safe subcommand",
			ctx:  context.Background(),
			args: []string{
				"dependabot",
				"safe",
				"--dependencies-json",
				`[{"updateType":"version-update:semver-patch"}]`,
			},
			lookupEnv:     noEnv,
			build:         fullBuild,
			wantCode:      runtime.ExitOK,
			wantStdoutAll: []string{"true\n"},
		},
		{
			name:          "dispatches bench help subcommand",
			ctx:           context.Background(),
			args:          []string{"bench", "--help"},
			lookupEnv:     noEnv,
			build:         fullBuild,
			wantCode:      runtime.ExitOK,
			wantStdoutAll: []string{"compare", "proving", "train"},
		},
		{
			name:          "bench compare relay rejects invalid kind",
			ctx:           context.Background(),
			args:          []string{"bench", "compare", "relay", "run", "java", "bin"},
			lookupEnv:     noEnv,
			build:         fullBuild,
			wantCode:      runtime.ExitUsage,
			wantStderrAll: []string{"want go or rust"},
		},
		{
			name:          "printed error returns ExitFailure without double printing to stderr",
			ctx:           context.Background(),
			args:          []string{"ci-ok", "--needs", "{}"},
			lookupEnv:     noEnv,
			wantCode:      runtime.ExitFailure,
			wantStdoutAll: []string{"::error::"},
			wantEmptyErr:  true,
		},
		{
			name:          "unprinted error returns ExitFailure with message on stderr",
			ctx:           context.Background(),
			args:          []string{"cache", "cleanup", "--repo", "bad"},
			lookupEnv:     noEnv,
			wantCode:      runtime.ExitFailure,
			wantStderrAll: []string{"toolkit:"},
		},
		{
			name: "dispatches retry with double-dash separator and command flags",
			ctx:  context.Background(),
			args: []string{
				"retry",
				"--attempts",
				"1",
				"--pause",
				"1ms",
				"--backoff",
				"linear",
				"--",
				"sh",
				"-c",
				"echo retry-ok",
			},
			lookupEnv:     noEnv,
			build:         fullBuild,
			wantCode:      runtime.ExitOK,
			wantStdoutAll: []string{"retry-ok\n"},
		},
		{
			name:       "nil ctx streams and lookupEnv handled safely",
			args:       []string{"--version"},
			nilStreams: true,
			build:      cli.BuildInfo{Version: "0.1.0"},
			wantCode:   runtime.ExitOK,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var stdoutBuf, stderrBuf bytes.Buffer
			var stdout, stderr io.Writer = &stdoutBuf, &stderrBuf
			if tc.failStdout {
				stdout = failingWriter{}
			} else if tc.nilStreams {
				stdout = nil
				stderr = nil
			}

			code := cli.Main(tc.ctx, tc.args, tc.stdin, stdout, stderr, tc.lookupEnv, tc.build)
			assert.Equal(t, tc.wantCode, code)
			for _, want := range tc.wantStdoutAll {
				assert.Contains(t, stdoutBuf.String(), want)
			}
			for _, want := range tc.wantStderrAll {
				assert.Contains(t, stderrBuf.String(), want)
			}
			if tc.wantEmptyErr {
				assert.Empty(t, stderrBuf.String())
			}
		})
	}
}

func TestSplitAndExpandArgs(t *testing.T) {
	t.Parallel()

	t.Run("shell args", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name    string
			input   string
			want    []string
			wantErr bool
		}{
			{
				name:  "double-quoted marker with spaces",
				input: `github pr-comment --marker "<!-- my marker -->" --body-file out.md`,
				want:  []string{"github", "pr-comment", "--marker", "<!-- my marker -->", "--body-file", "out.md"},
			},
			{
				name:  "single-quoted and multiline args",
				input: "retry\n  --attempts 2\n  -- 'echo hello world'",
				want:  []string{"retry", "--attempts", "2", "--", "echo hello world"},
			},
			{
				name:  "escaped characters outside and inside double quotes",
				input: `a\ b "x\"y\\z\n"`,
				want:  []string{"a b", `x"y\z\n`},
			},
			{
				name:    "unclosed double quote fails",
				input:   `--marker "oops`,
				wantErr: true,
			},
			{
				name:    "unclosed single quote fails",
				input:   `--marker 'oops`,
				wantErr: true,
			},
			{
				name:    "trailing backslash fails",
				input:   `--marker \`,
				wantErr: true,
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got, err := cli.SplitShellArgs(tc.input)
				if tc.wantErr {
					assert.Error(t, err)
					return
				}
				assert.NoError(t, err)
				assert.Equal(t, tc.want, got)
			})
		}
	})

	t.Run("dispatch modes in cli.Main", func(t *testing.T) {
		t.Parallel()

		noEnv := func(string) (string, bool) { return "", false }
		tests := []struct {
			name          string
			args          []string
			wantCode      int
			wantStdoutAll []string
			wantStderrAll []string
		}{
			{
				name: "run-args-shell preserves spaces in quoted argument",
				args: []string{
					"--run-args-shell",
					"retry --attempts 1 --pause 1ms -- sh -c \"echo hello world\"",
				},
				wantCode:      runtime.ExitOK,
				wantStdoutAll: []string{"hello world\n"},
			},
			{
				name: "run-args-json passes array arguments",
				args: []string{
					"--run-args-json",
					`["retry","--attempts","1","--pause","1ms","--","sh","-c","echo json ok"]`,
				},
				wantCode:      runtime.ExitOK,
				wantStdoutAll: []string{"json ok\n"},
			},
			{
				name: "run-args-lines passes one arg per line",
				args: []string{
					"--run-args-lines",
					"retry\n--attempts\n1\n--pause\n1ms\n--\nsh\n-c\necho line ok\n\n",
				},
				wantCode:      runtime.ExitOK,
				wantStdoutAll: []string{"line ok\n"},
			},
			{
				name:          "invalid json fails with ExitUsage",
				args:          []string{"--run-args-json", `{not-array}`},
				wantCode:      runtime.ExitUsage,
				wantStderrAll: []string{"parse JSON args array"},
			},
			{
				name:          "null json fails with ExitUsage",
				args:          []string{"--run-args-json", `null`},
				wantCode:      runtime.ExitUsage,
				wantStderrAll: []string{"not null"},
			},
			{
				name:          "unclosed quote in shell mode fails with ExitUsage",
				args:          []string{"--run-args-shell", `ci-ok --needs "{`},
				wantCode:      runtime.ExitUsage,
				wantStderrAll: []string{"unclosed double quote"},
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var stdout, stderr bytes.Buffer
				code := cli.Main(
					context.Background(),
					tc.args,
					nil,
					&stdout,
					&stderr,
					noEnv,
					cli.BuildInfo{Version: "test"},
				)
				assert.Equal(t, tc.wantCode, code)
				for _, want := range tc.wantStdoutAll {
					assert.Contains(t, stdout.String(), want)
				}
				for _, want := range tc.wantStderrAll {
					assert.Contains(t, stderr.String(), want)
				}
			})
		}
	})

	t.Run("resolve argv0 maps toolkit-import-binary", func(t *testing.T) {
		t.Parallel()
		got := cli.ResolveArgv0(
			"/usr/local/bin/toolkit-import-binary",
			[]string{"zigbuild", "--target=x86_64-unknown-linux-gnu"},
		)
		assert.Equal(
			t,
			[]string{"release", "import-binary", "--", "zigbuild", "--target=x86_64-unknown-linux-gnu"},
			got,
		)
		auditable := cli.ResolveArgv0(`C:\bin\toolkit-cargo-auditable.exe`, []string{"zigbuild", "--release"})
		assert.Equal(t, []string{"rust", "auditable", "--", "zigbuild", "--release"}, auditable)
		same := cli.ResolveArgv0("toolkit", []string{"ci-ok"})
		assert.Equal(t, []string{"ci-ok"}, same)
	})
}

// The one-at-a-time mode of pgo overlap exists for its benchmark and is not part of the command line.
func TestCLIGoPGOOverlapHasNoSequentialFlag(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	code := cli.Main(t.Context(), []string{"go", "pgo", "overlap", "a.pgo", "b.pgo", "--sequential"},
		strings.NewReader(""), &stdout, &stderr,
		func(string) (string, bool) { return "", false }, cli.BuildInfo{Version: "test"})

	assert.Equal(t, runtime.ExitUsage, code)
	assert.Contains(t, stderr.String(), "unknown flag --sequential")
}

func TestCLIGoPGOValidateDefaults(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	var smallBuf bytes.Buffer
	require.NoError(t, pprof.Lookup("threadcreate").WriteTo(&smallBuf, 0))
	require.Greater(t, smallBuf.Len(), 0)
	require.Less(t, smallBuf.Len(), 4096)

	smallProf := filepath.Join(dir, "small.pgo")
	require.NoError(t, os.WriteFile(smallProf, smallBuf.Bytes(), 0o600))

	gr, err := gzip.NewReader(bytes.NewReader(smallBuf.Bytes()))
	require.NoError(t, err)
	raw, err := io.ReadAll(gr)
	require.NoError(t, err)
	require.NoError(t, gr.Close())

	var normalBuf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&normalBuf, gzip.NoCompression)
	require.NoError(t, err)
	_, err = gw.Write(raw)
	require.NoError(t, err)
	// Append a valid protobuf string_table entry (field 6, wire type 2) to pad past 4096 bytes.
	pad := append([]byte{0x32, 0x88, 0x27}, bytes.Repeat([]byte("a"), 5000)...)
	_, err = gw.Write(pad)
	require.NoError(t, err)
	require.NoError(t, gw.Close())
	require.GreaterOrEqual(t, normalBuf.Len(), 4096)
	require.LessOrEqual(t, normalBuf.Len(), 2097152)

	normalProf := filepath.Join(dir, "normal.pgo")
	require.NoError(t, os.WriteFile(normalProf, normalBuf.Bytes(), 0o600))

	bigProf := filepath.Join(dir, "big.pgo")
	require.NoError(t, os.WriteFile(bigProf, bytes.Repeat([]byte("a"), 2097153), 0o600))

	noEnv := func(string) (string, bool) { return "", false }
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{
			name:       "default min rejects small profile",
			args:       []string{"go", "pgo", "validate", smallProf},
			wantCode:   runtime.ExitFailure,
			wantStderr: "below minimum 4096",
		},
		{
			name:       "min-bytes 0 accepts small profile",
			args:       []string{"go", "pgo", "validate", "--min-bytes", "0", smallProf},
			wantCode:   runtime.ExitOK,
			wantStdout: "valid Go PGO profile:",
		},
		{
			name:       "default max rejects oversized profile",
			args:       []string{"go", "pgo", "validate", bigProf},
			wantCode:   runtime.ExitFailure,
			wantStderr: "above maximum 2097152",
		},
		{
			name:       "default bounds accept 4KiB+ profile",
			args:       []string{"go", "pgo", "validate", normalProf},
			wantCode:   runtime.ExitOK,
			wantStdout: "valid Go PGO profile:",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := cli.Main(
				context.Background(),
				tc.args,
				nil,
				&stdout,
				&stderr,
				noEnv,
				cli.BuildInfo{Version: "test"},
			)
			assert.Equal(t, tc.wantCode, code, "stdout=%q stderr=%q", stdout.String(), stderr.String())
			if tc.wantStdout != "" {
				assert.Contains(t, stdout.String(), tc.wantStdout)
			}
			if tc.wantStderr != "" {
				assert.Contains(t, stderr.String(), tc.wantStderr)
			}
		})
	}
}
