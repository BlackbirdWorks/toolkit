package step_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/step"
)

func makeStepRT(outPath, sumPath string) (*runtime.Runtime, *bytes.Buffer) {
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

func TestStep_ExtraPaths(t *testing.T) {
	t.Parallel()

	t.Run("soft missing command and non-existent binary", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		out := filepath.Join(dir, "gh.out")
		rt, _ := makeStepRT(out, "")
		require.ErrorContains(t, (&step.SoftCmd{Command: []string{"--"}}).Run(rt), "missing command")
		require.Error(t, (&step.SoftCmd{Command: []string{"/no/such/toolkit-test-bin"}}).Run(rt))
		data, err := os.ReadFile(out)
		require.NoError(t, err)
		assert.Contains(t, string(data), "cause=exit 1:")
	})

	t.Run("extract cause joins warning with exit failure", func(t *testing.T) {
		t.Parallel()
		got := step.ExtractCause("::warning title=PGO::fallback used\nsome info\n", "PGO", 2)
		assert.Equal(t, "exit 2: some info; fallback used", got)
	})

	t.Run("report invalid step, bad needs json, skipped and cancelled steps", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		out := filepath.Join(dir, "gh.out")
		sum := filepath.Join(dir, "sum.md")
		rt, stdout := makeStepRT(out, sum)
		require.ErrorContains(t, (&step.ReportCmd{Steps: []string{"no-equals"}}).Run(rt), "invalid --step")
		require.ErrorContains(t, (&step.ReportCmd{FromNeeds: "{bad"}).Run(rt), "parse --from-needs JSON")

		rt2, stdout2 := makeStepRT(out, sum)
		require.NoError(t, (&step.ReportCmd{
			Steps: []string{"skip=skipped=", "cancel=cancelled=", "ok=success="},
		}).Run(rt2))
		assert.NotContains(t, stdout2.String(), "skip:")
		assert.NotContains(t, stdout2.String(), "ok:")
		assert.Contains(t, stdout2.String(), "cancel: cancelled, see the step log")
		assert.Empty(t, stdout.String())
	})
}
