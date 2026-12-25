package proc_test

import (
	"bufio"
	"context"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/proc"
)

// child ignores the signals in its grandchild, so only a kill of the whole group removes both.
func child(onInt, onTerm string) string {
	return `trap '' INT TERM; sleep 600 & trap '` + onInt + `' INT; trap '` + onTerm + `' TERM
echo ready; while :; do :; done`
}

func TestSignalsStopTheGroup(t *testing.T) {
	t.Parallel()

	const (
		report = "echo got INT"
		leave  = "echo got INT; exit 0"
		onTerm = "echo got TERM; exit 0"
	)
	tests := []struct {
		name    string
		script  string
		stop    time.Duration
		relay   bool
		signals int
		want    []string
		absent  string
	}{
		{name: "interrupt", script: child(leave, onTerm), stop: time.Hour, signals: 1, want: []string{"got INT"}},
		{
			name: "terminate after the wait", script: child(report, onTerm), stop: time.Millisecond, signals: 1,
			want: []string{"got INT", "got TERM"},
		},
		{
			name: "kill after the grace", script: child(report, "echo got TERM"), stop: time.Millisecond, signals: 1,
			want: []string{"got INT", "got TERM"},
		},
		{
			name: "second signal kills", script: child(report, onTerm), stop: time.Hour, signals: 2,
			want: []string{"got INT"}, absent: "got TERM",
		},
		{
			name: "second signal to a wrapper terminates first", script: child(report, onTerm), stop: time.Hour,
			relay: true, signals: 2, want: []string{"got INT", "got TERM"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			signals := make(chan os.Signal)
			restored := make(chan struct{})
			ctx, stop := proc.NotifyContext(context.Background(), signals, func() { close(restored) })
			defer stop()
			// every process of the group holds the write end: the end of the file means they are all gone
			read, write, err := os.Pipe()
			require.NoError(t, err)
			defer read.Close()
			cmd := proc.Command(ctx, "bash", "-c", tc.script)
			cmd.Stdout = write
			cmd.StopTimeout, cmd.Relay = tc.stop, tc.relay
			done := make(chan error, 1)
			go func() {
				done <- cmd.Run()
				_ = write.Close()
			}()

			out := bufio.NewReader(read)
			got := readUntil(t, out, "ready")
			signals <- syscall.SIGINT
			if tc.signals == 2 {
				got += readUntil(t, out, "got INT")
				signals <- syscall.SIGTERM
				<-restored
			}
			rest, err := io.ReadAll(out)
			require.NoError(t, err)
			got += string(rest)
			require.Error(t, <-done)
			for _, want := range tc.want {
				assert.Contains(t, got, want)
			}
			if tc.absent != "" {
				assert.NotContains(t, got, tc.absent)
			}
		})
	}
}

func readUntil(t *testing.T, r *bufio.Reader, want string) string {
	t.Helper()
	var all string
	for {
		line, err := r.ReadString('\n')
		require.NoError(t, err, "output so far: %s", all)
		all += line
		if line == want+"\n" {
			return all
		}
	}
}

func TestOutput(t *testing.T) {
	t.Parallel()

	none := filepath.Join(t.TempDir(), "none")
	tests := []struct {
		name     string
		argv     []string
		combined bool
		want     string
		wantErr  string
	}{
		{name: "stdout", argv: []string{"bash", "-c", "echo out; echo err >&2"}, want: "out\n"},
		{name: "both", argv: []string{"bash", "-c", "echo out; echo err >&2"}, combined: true, want: "out\nerr\n"},
		{name: "failure", argv: []string{"bash", "-c", "exit 3"}, wantErr: "exit status 3"},
		{name: "no program", argv: []string{none}, wantErr: "no such file"},
		{name: "left a process behind", argv: []string{"bash", "-c", "sleep 600 & echo out"}, want: "out\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := proc.Command(context.Background(), tc.argv[0], tc.argv[1:]...)
			cmd.StopTimeout, cmd.Reap = time.Millisecond, true
			run := cmd.Output
			if tc.combined {
				run = cmd.CombinedOutput
			}
			out, err := run()
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, string(out))
		})
	}
}

func TestStopReleasesTheWatcher(t *testing.T) {
	t.Parallel()

	ctx, stop := proc.NotifyContext(context.Background(), make(chan os.Signal), func() {})
	stop()
	stop()
	require.ErrorIs(t, ctx.Err(), context.Canceled)
}
