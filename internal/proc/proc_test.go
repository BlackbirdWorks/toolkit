//go:build unix

package proc_test

import (
	"bufio"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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

// The command has exited, but what it left behind still holds its output when the context is cancelled.
func TestCancelWhileOutputIsPending(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		reap bool
	}{
		{name: "command"},
		{name: "command whose leftovers are reaped", reap: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			read, write, err := os.Pipe()
			require.NoError(t, err)
			defer read.Close()
			require.NoError(t, read.SetReadDeadline(time.Now().Add(30*time.Second)))
			// not a file, so that Run has output to wait for
			cmd := proc.Command(ctx, "bash", "-c", "sleep 600 & echo $$")
			cmd.Stdout = struct{ io.Writer }{write}
			cmd.StopTimeout, cmd.Reap = time.Second, tc.reap
			done := make(chan error, 1)
			go func() { done <- cmd.Run() }()

			line, err := bufio.NewReader(read).ReadString('\n')
			require.NoError(t, err)
			pid, err := strconv.Atoi(strings.TrimSpace(line))
			require.NoError(t, err)
			// gone, not only exited: Run has then collected its status
			require.Eventually(t, func() bool { return syscall.Kill(pid, 0) != nil }, 10*time.Second, time.Millisecond)
			cancel()
			require.ErrorIs(t, <-done, context.Canceled)
		})
	}
}

func TestSignalIsTheCause(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		sig  os.Signal
		want string
	}{
		{name: "interrupt", sig: os.Interrupt, want: "signal: interrupt"},
		{name: "terminate", sig: syscall.SIGTERM, want: "signal: terminated"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			signals := make(chan os.Signal)
			ctx, stop := proc.NotifyContext(context.Background(), signals, func() {})
			defer stop()
			signals <- tc.sig
			<-ctx.Done()
			assert.EqualError(t, context.Cause(ctx), tc.want)
		})
	}
}

func TestCleanupContextSecondSignal(t *testing.T) {
	t.Parallel()

	signals := make(chan os.Signal)
	restored := make(chan struct{})
	ctx, stop := proc.NotifyContext(context.Background(), signals, func() { close(restored) })
	defer stop()

	cleanCtx, cleanCancel := proc.CleanupContext(ctx, time.Hour)
	defer cleanCancel()

	// First signal cancels ctx, leaving cleanCtx active for teardown.
	signals <- syscall.SIGINT
	<-ctx.Done()
	require.NoError(t, cleanCtx.Err())

	// Second signal cancels cleanCtx immediately.
	signals <- syscall.SIGTERM
	<-restored
	<-cleanCtx.Done()
	assert.ErrorIs(t, cleanCtx.Err(), context.Canceled)

	// Plain context without NotifyContext still returns a usable bounded cleanup context.
	plainCtx, plainCancel := proc.CleanupContext(context.Background(), time.Minute)
	defer plainCancel()
	assert.NoError(t, plainCtx.Err())
}
