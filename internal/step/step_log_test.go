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

func TestSoftLog(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		script   string
		wantLog  string
		wantCode int
	}{
		{name: "stdout only", script: "echo out; echo err >&2", wantLog: "out\n"},
		{name: "kept on failure", script: "echo out; exit 3", wantLog: "out\n", wantCode: 3},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log := filepath.Join(t.TempDir(), "log")
			var stdout bytes.Buffer
			err := (&step.SoftCmd{Log: log, Command: []string{"bash", "-c", tc.script}}).Run(&runtime.Runtime{
				Ctx: context.Background(), Stdin: &bytes.Buffer{}, Stdout: &stdout,
			})
			assert.Equal(t, tc.wantCode, runtime.ExitCodeOf(err))
			data, rerr := os.ReadFile(log)
			require.NoError(t, rerr)
			assert.Equal(t, tc.wantLog, string(data))
			assert.Contains(t, stdout.String(), "out\n")
		})
	}
}
