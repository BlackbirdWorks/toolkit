package retry_test

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/retry"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func TestComputeDelay(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		base    time.Duration
		backoff string
		attempt int
		want    time.Duration
	}{
		{name: "fixed", base: 2 * time.Second, backoff: "fixed", attempt: 3, want: 2 * time.Second},
		{name: "linear", base: 2 * time.Second, backoff: "linear", attempt: 3, want: 6 * time.Second},
		{name: "exponential", base: 2 * time.Second, backoff: "exponential", attempt: 3, want: 8 * time.Second},
		{name: "zero base", base: 0, backoff: "fixed", attempt: 1, want: 0},
		{name: "exponential caps shift", base: time.Millisecond, backoff: "exponential", attempt: 20, want: 1024 * time.Millisecond},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, retry.ComputeDelay(tc.base, tc.backoff, tc.attempt))
		})
	}
}

func TestRetryCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		buildCmd     func(dir string) retry.Cmd
		wantErr      bool
		wantExitCode int
		wantStderr   string
	}{
		{
			name: "succeeds on second attempt",
			buildCmd: func(dir string) retry.Cmd {
				marker := filepath.Join(dir, "attempt")
				return retry.Cmd{
					Attempts: 3,
					Pause:    time.Millisecond,
					Backoff:  "fixed",
					Command:  []string{"bash", "-c", `test "$RETRY_ATTEMPT" -eq 2 && echo ok > "$1"`, "_", marker},
				}
			},
		},
		{
			name: "strips leading double-dash separator",
			buildCmd: func(_ string) retry.Cmd {
				return retry.Cmd{
					Attempts: 1,
					Pause:    time.Millisecond,
					Backoff:  "linear",
					Command:  []string{"--", "bash", "-c", "exit 0"},
				}
			},
		},
		{
			name: "preserves non-zero exit code after exhausting attempts",
			buildCmd: func(_ string) retry.Cmd {
				return retry.Cmd{
					Attempts: 2,
					Pause:    time.Millisecond,
					Backoff:  "linear",
					Command:  []string{"bash", "-c", "exit 7"},
				}
			},
			wantErr:      true,
			wantExitCode: 7,
		},
		{
			name: "rejects zero attempts",
			buildCmd: func(_ string) retry.Cmd {
				return retry.Cmd{Attempts: 0, Command: []string{"true"}}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitUsage,
		},
		{
			name: "rejects empty command",
			buildCmd: func(_ string) retry.Cmd {
				return retry.Cmd{Attempts: 1}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitUsage,
		},
		{
			name: "rejects bare double-dash separator",
			buildCmd: func(_ string) retry.Cmd {
				return retry.Cmd{Attempts: 1, Command: []string{"--"}}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitUsage,
		},
		{
			name: "logs exec error to stderr when binary is missing",
			buildCmd: func(_ string) retry.Cmd {
				return retry.Cmd{
					Attempts: 1,
					Pause:    time.Millisecond,
					Backoff:  "linear",
					Command:  []string{"--", "/nonexistent-toolkit-retry-bin"},
				}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitFailure,
			wantStderr:   "retry:",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var stderr bytes.Buffer
			rt := &runtime.Runtime{
				Ctx:    context.Background(),
				Stdin:  &bytes.Buffer{},
				Stdout: &bytes.Buffer{},
				Stderr: &stderr,
			}
			cmd := tc.buildCmd(t.TempDir())
			err := cmd.Run(rt)
			if tc.wantStderr != "" {
				assert.Contains(t, stderr.String(), tc.wantStderr)
			}
			if tc.wantErr {
				require.Error(t, err)
				assert.Equal(t, tc.wantExitCode, runtime.ExitCodeOf(err))
				return
			}
			require.NoError(t, err)
		})
	}
}
