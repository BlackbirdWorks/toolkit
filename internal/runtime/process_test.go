package runtime_test

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func TestProcessExitCode(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == "windows" {
		t.Skip("POSIX signals")
	}

	tests := []struct {
		name   string
		script string
		want   int
	}{
		{name: "exit status", script: "exit 3", want: 3},
		{name: "terminated", script: "kill -TERM $$", want: 143},
		{name: "killed", script: "kill -KILL $$", want: 137},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var exitErr *exec.ExitError
			require.ErrorAs(t, exec.Command("sh", "-c", tt.script).Run(), &exitErr)
			assert.Equal(t, tt.want, runtime.ProcessExitCode(exitErr))
		})
	}
}

func TestRedactToolPath(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "hidden-value")

	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "other error", err: errors.New("plain"), want: "plain"},
		{
			name: "name not on PATH",
			err:  fmt.Errorf("run gh: %w", exec.Command("hidden-value").Run()),
			want: "run gh: exec: ",
		},
		{
			name: "path that does not exist",
			err:  fmt.Errorf("run gh: %w", exec.Command(missing).Run()),
			want: "run gh: ",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := runtime.RedactToolPath(tt.err)
			assert.Contains(t, got, tt.want)
			assert.NotContains(t, got, "hidden-value")
		})
	}
}
