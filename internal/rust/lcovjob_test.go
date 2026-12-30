//go:build unix

package rust_test

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/cli"
	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

//go:embed testdata/jobs.yaml
var jobsYAML string

const fakeCargo = `#!/bin/sh
case "$*" in
"llvm-cov show-env --sh") echo "export SHOWN=yes"; exit 0 ;;
metadata*) echo '{"target_directory":"/built"}'; exit 0 ;;
esac
echo "$MARK $*" >> log
case "$*" in *"$(cat fail 2>/dev/null || echo never)"*) exit 3 ;; esac
`

const gatedLine = "#![cfg(feature = \"emulator\")]\n"

// workspace writes a fake cargo, the config and the test files, and returns the root.
func workspace(t *testing.T, files map[string]string) string {
	t.Helper()
	all := map[string]string{
		"jobs.yaml":                      jobsYAML,
		"crates/a/Cargo.toml":            "[package]\nname = \"relay-a\"\n",
		"crates/b/Cargo.toml":            "[package]\nname = \"b\"\n",
		"crates/b/tests/emu.rs":          gatedLine,
		"crates/a/tests/other.rs":        "// x\r\n" + strings.TrimSpace(gatedLine) + "\r\n",
		"crates/a/tests/differential.rs": gatedLine,
		"crates/a/tests/plain.rs":        "",
	}
	for name, content := range files {
		all[name] = content
	}
	root := t.TempDir()
	for name, content := range all {
		path := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	testhelpers.WriteExec(t, filepath.Join(root, "cargo"), fakeCargo)
	return root
}

func coverageJob(t *testing.T, root, job string, extra ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	args := append([]string{
		"rust", "coverage", "test", job, "--config", filepath.Join(root, "jobs.yaml"), "--root", root,
		"--cargo", filepath.Join(root, "cargo"), "--out", filepath.Join(root, "out", "x.info"),
	}, extra...)
	code := cli.Main(context.Background(), args, strings.NewReader(""), &out, &errOut,
		func(string) (string, bool) { return "", false }, cli.BuildInfo{})
	return code, out.String(), errOut.String()
}

func TestCoverageJobs(t *testing.T) {
	t.Parallel()

	const (
		clean  = "from-config llvm-cov clean --workspace\n"
		gated  = "from-config llvm-cov --no-report --locked --workspace --features "
		report = "from-config llvm-cov report --locked --lcov --output-path "
	)
	tests := []struct {
		job  string
		want []string
	}{
		{job: "test", want: []string{"from-config llvm-cov --no-report --locked --workspace\n"}},
		{job: "emulator", want: []string{
			gated + "b/emulator --test emu -- --nocapture\n",
			gated + "relay-a/emulator --test other -- --nocapture\n",
		}},
		{job: "differential", want: []string{gated + "relay-a/emulator --test differential -- --nocapture\n"}},
		{job: "provider-tests", want: []string{"run from-config /built/llvm-cov-target yes\n"}},
	}
	for _, tc := range tests {
		t.Run(tc.job, func(t *testing.T) {
			t.Parallel()
			root := workspace(t, nil)

			code, stdout, stderr := coverageJob(t, root, tc.job)

			require.Equal(t, 0, code, stderr)
			log, err := os.ReadFile(filepath.Join(root, "log"))
			require.NoError(t, err)
			want := clean + strings.Join(tc.want, "") + report + filepath.Join(root, "out", "x.info") + "\n"
			assert.Equal(t, want, string(log))
			assert.Equal(t, len(tc.want)+2, strings.Count(stdout, "ok   "))
		})
	}
}

func TestCoverageJobFailures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		job   string
		files map[string]string
		code  int
		want  string
	}{
		{name: "clean fails", job: "test", files: map[string]string{"fail": "clean"}, code: 1, want: "clean"},
		{name: "test fails", job: "test", files: map[string]string{"fail": "no-report"}, code: 1, want: "no-report"},
		{
			name:  "gated fails",
			job:   "emulator",
			files: map[string]string{"fail": "b/emulator"},
			code:  1,
			want:  "b/emulator",
		},
		{name: "report fails", job: "test", files: map[string]string{"fail": "lcov"}, code: 1, want: "report"},
		{name: "unknown job", job: "nope", code: 2, want: `no job "nope"`},
		{
			name: "other gate", job: "emulator", code: 2, want: "not gated by the line",
			files: map[string]string{"crates/a/tests/bad.rs": `#[cfg(feature = "emulator")]`},
		},
		{
			name: "compact gate", job: "emulator", code: 2, want: "not gated by the line",
			files: map[string]string{"crates/a/tests/bad.rs": `#![cfg(feature="emulator")]`},
		},
		{
			name: "no manifest of the crate", job: "emulator", code: 2, want: "Cargo.toml",
			files: map[string]string{"crates/c/tests/x.rs": gatedLine},
		},
		{
			name: "crate without a name", job: "emulator", code: 2, want: "no package name",
			files: map[string]string{"crates/a/Cargo.toml": "[workspace]\n"},
		},
		{
			name: "nothing selected", job: "differential", code: 2, want: "no test file",
			files: map[string]string{"crates/a/tests/differential.rs": ""},
		},
		{name: "no config", job: "test", files: map[string]string{"jobs.yaml": ""}, code: 2, want: "parse"},
		{name: "unknown field", job: "test", files: map[string]string{"jobs.yaml": "nope: 1\n"}, code: 2, want: "nope"},
		{
			name: "gated and run", job: "a", code: 2, want: "not both",
			files: map[string]string{"jobs.yaml": "jobs: [{name: a, gated: true, run: [x]}]\n"},
		},
		{
			name: "gated without feature", job: "a", code: 2, want: "set feature",
			files: map[string]string{"jobs.yaml": "jobs: [{name: a, gated: true}]\n"},
		},
		{
			name: "only without gated", job: "a", code: 2, want: "need gated",
			files: map[string]string{"jobs.yaml": "jobs: [{name: a, only: x}]\n"},
		},
		{
			name: "bad only",
			job:  "a",
			code: 2,
			want: "only:",
			files: map[string]string{
				"jobs.yaml": "feature: f\ntests: [x]\njobs: [{name: a, gated: true, only: '('}]\n",
			},
		},
		{
			name: "bad skip",
			job:  "a",
			code: 2,
			want: "skip:",
			files: map[string]string{
				"jobs.yaml": "feature: f\ntests: [x]\njobs: [{name: a, gated: true, skip: '('}]\n",
			},
		},
		{
			name: "bad pattern", job: "a", code: 2, want: "tests pattern",
			files: map[string]string{"jobs.yaml": "feature: f\ntests: ['[']\njobs: [{name: a, gated: true}]\n"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := workspace(t, tc.files)

			code, _, stderr := coverageJob(t, root, tc.job)

			assert.Equal(t, tc.code, code, stderr)
			assert.Contains(t, stderr, tc.want)
		})
	}
}

func TestCoverageJobJSON(t *testing.T) {
	t.Parallel()
	root := workspace(t, map[string]string{"fail": "no-report"})

	code, stdout, stderr := coverageJob(t, root, "test", "--json")

	require.Equal(t, 1, code, stderr)
	var got struct {
		OK    bool `json:"ok"`
		Steps []struct {
			OK bool `json:"ok"`
		} `json:"steps"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	assert.False(t, got.OK)
	require.Len(t, got.Steps, 2)
	assert.True(t, got.Steps[0].OK)
	assert.False(t, got.Steps[1].OK)
}
