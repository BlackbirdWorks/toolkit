package step_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/step"
)

func makeRT(outPath, sumPath string) (*runtime.Runtime, *bytes.Buffer) {
	var stdout bytes.Buffer
	rt := &runtime.Runtime{
		Ctx:    context.Background(),
		Stdin:  &bytes.Buffer{},
		Stdout: &stdout,
		Stderr: &bytes.Buffer{},
		LookupEnv: func(k string) (string, bool) {
			switch k {
			case "GITHUB_OUTPUT":
				return outPath, outPath != ""
			case "GITHUB_STEP_SUMMARY":
				return sumPath, sumPath != ""
			default:
				return "", false
			}
		},
	}
	return rt, &stdout
}

func TestSoftCmd(t *testing.T) {
	t.Parallel()

	// Ported from semaffore/.github/ci-scripts/test-release-scripts.sh
	tests := []struct {
		name      string
		script    string
		wantCode  int
		wantCause string
	}{
		{
			name:      "passed nothing to say",
			script:    "echo fine",
			wantCode:  0,
			wantCause: "",
		},
		{
			name:      "failed captures first error line",
			script:    "echo 'Compiling x'; echo \"error[E0463]: can't find crate\" >&2; echo 'error: could not compile'; exit 101",
			wantCode:  101,
			wantCause: "exit 101: error[E0463]: can't find crate",
		},
		{
			name:      "failed without error line captures last non-empty line",
			script:    "echo starting; echo 'the relay did not get ready'; echo; exit 1",
			wantCode:  1,
			wantCause: "exit 1: the relay did not get ready",
		},
		{
			name:      "failed with no output records no output",
			script:    "exit 2",
			wantCode:  2,
			wantCause: "exit 2: no output",
		},
		{
			name:      "passed with PGO warnings records joined warnings",
			script:    "echo '::warning title=PGO::a: no profile'; echo '::warning title=PGO::b: no binary'",
			wantCode:  0,
			wantCause: "a: no profile; b: no binary",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			outPath := filepath.Join(dir, "gh.out")
			rt, _ := makeRT(outPath, "")
			err := (&step.SoftCmd{
				Title:   "PGO",
				Command: []string{"--", "bash", "-c", tc.script},
			}).Run(rt)
			assert.Equal(t, tc.wantCode, runtime.ExitCodeOf(err))
			data, _ := os.ReadFile(outPath)
			got := ""
			for _, ln := range strings.Split(string(data), "\n") {
				if rest, ok := strings.CutPrefix(ln, "cause="); ok {
					got = rest
				}
			}
			assert.Equal(t, tc.wantCause, got)
		})
	}
}

func TestReportCmd(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	outPath := filepath.Join(dir, "gh.out")
	sumPath := filepath.Join(dir, "gh.sum")
	rt, stdout := makeRT(outPath, sumPath)

	err := (&step.ReportCmd{
		Title: "PGO",
		Steps: []string{
			"build it=failure=exit 101: error: x",
			"upload it=skipped=",
			"download it=failure=",
			"ship it=success=no profile",
		},
		FromNeeds:  `{"pgo-build":{"outputs":{"pgo-failed":"missed"}}}`,
		OutputName: "pgo-failed",
	}).Run(rt)
	require.NoError(t, err)

	want := "build it: exit 101: error: x | download it: failure, see the step log | ship it: no profile | pgo-build: missed"
	outData, readErr := os.ReadFile(outPath)
	require.NoError(t, readErr)
	assert.Contains(t, string(outData), "failed="+want+"\n")
	assert.Contains(t, stdout.String(), "::warning title=PGO::build it: exit 101")
	sumData, readErr := os.ReadFile(sumPath)
	require.NoError(t, readErr)
	assert.Contains(t, string(sumData), "WARNING: ship it: no profile")
}
