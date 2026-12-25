package step_test

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/step"
)

// Cancelling step soft interrupts the whole group of its command and leaves nothing running.
func TestSoftCancel(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	read, write, err := os.Pipe()
	require.NoError(t, err)
	defer read.Close()
	done := make(chan error, 1)
	script := `trap '' INT; sleep 600 & trap 'echo stopped cleanly >&3; exit 0' INT
echo ready >&3; while :; do :; done`
	go func() {
		done <- (&step.SoftCmd{
			StopTimeout: 2 * time.Second, Command: []string{"bash", "-c", "exec 3>&1; " + script},
		}).Run(&runtime.Runtime{
			Ctx: ctx, Stdin: &bytes.Buffer{}, Stdout: write,
		})
		_ = write.Close()
	}()
	out := bufio.NewReader(read)
	line, err := out.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "ready\n", line)
	cancel()
	rest, err := io.ReadAll(out)
	require.NoError(t, err)
	assert.Contains(t, string(rest), "stopped cleanly\n")
	<-done
}

func TestSoftLogNotWritable(t *testing.T) {
	t.Parallel()

	var stdout bytes.Buffer
	log := filepath.Join(t.TempDir(), "none", "log")
	err := (&step.SoftCmd{Log: log, Command: []string{"bash", "-c", "echo ran; exit 3"}}).Run(&runtime.Runtime{
		Ctx: context.Background(), Stdin: &bytes.Buffer{}, Stdout: &stdout,
	})
	assert.Equal(t, 3, runtime.ExitCodeOf(err))
	assert.Contains(t, stdout.String(), "--log is not written")
	assert.Contains(t, stdout.String(), "ran\n")
}

func TestReportErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cmd     step.ReportCmd
		summary string
		wantErr string
	}{
		{name: "bad step", cmd: step.ReportCmd{Steps: []string{"x"}}, wantErr: "invalid --step"},
		{name: "bad needs", cmd: step.ReportCmd{FromNeeds: "{"}, wantErr: "parse --from-needs"},
		{
			name: "no summary for a step", cmd: step.ReportCmd{Steps: []string{"x=failure"}},
			summary: "/nonexistent/s", wantErr: "/nonexistent/s",
		},
		{
			name: "no summary for a job", summary: "/nonexistent/s", wantErr: "/nonexistent/s",
			cmd: step.ReportCmd{FromNeeds: `{"j":{"outputs":{"o":"v"}}}`, OutputName: "o"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt, _ := makeRT("", tc.summary)
			require.ErrorContains(t, tc.cmd.Run(rt), tc.wantErr)
		})
	}
}
