package step_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/step"
)

// Every write to /dev/full fails, as on a full disk. The command keeps its output and its status.
func TestSoftLogCannotBeWritten(t *testing.T) {
	t.Parallel()

	// the pipe between the two writes lets the first failure happen before the second write
	const script = `echo one; for i in {1..2000}; do echo more; done; echo two`
	tests := []struct {
		name     string
		script   string
		wantCode int
	}{
		{name: "success stays", script: script},
		{name: "exit status stays", script: script + "; exit 3", wantCode: 3},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout bytes.Buffer
			err := (&step.SoftCmd{Log: "/dev/full", Command: []string{"bash", "-c", tc.script}}).Run(&runtime.Runtime{
				Ctx: context.Background(), Stdin: &bytes.Buffer{}, Stdout: &stdout,
				LookupEnv: func(string) (string, bool) { return "", false },
			})
			assert.Equal(t, tc.wantCode, runtime.ExitCodeOf(err))
			require.Contains(t, stdout.String(), "one\n")
			assert.Contains(t, stdout.String(), "two\n")
			assert.Equal(t, 1, strings.Count(stdout.String(), "::warning title=PGO::--log is incomplete: "))
		})
	}
}
