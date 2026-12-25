package proc_test

import (
	"bufio"
	"context"
	"io"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

// A child whose stdin is a terminal stays in this process's group: a signal the terminal sends is not sent
// to it again, and everything else signals the child alone.
func TestSignalsWithATerminalAsStdin(t *testing.T) {
	t.Parallel()

	const (
		script = `trap 'echo got INT' INT; trap 'echo got TERM; exit 0' TERM; echo ready; while :; do :; done`
		deaf   = `trap 'echo got INT' INT; trap 'echo got TERM' TERM; echo ready; while :; do :; done`
	)
	tests := []struct {
		name   string
		script string
		stop   time.Duration
		relay  bool
		first  os.Signal
		second os.Signal
		// cancel ends the context without a signal
		cancel bool
		want   []string
		absent []string
	}{
		{
			name: "a terminal signal is not sent again", script: script, stop: time.Millisecond, first: os.Interrupt,
			want: []string{"got TERM"}, absent: []string{"got INT"},
		},
		{
			// toolkit cannot tell it from the terminal's: SIGTERM or a second signal is the way to stop at once
			name: "a second interrupt sent to toolkit alone stops the child", script: script, stop: time.Hour,
			first: os.Interrupt, second: os.Interrupt, absent: []string{"got INT", "got TERM"},
		},
		{
			name: "a cancellation without a signal interrupts the child", script: script, stop: time.Millisecond,
			cancel: true, want: []string{"got INT", "got TERM"},
		},
		{
			name: "another signal interrupts the child", script: script, stop: time.Millisecond, first: syscall.SIGTERM,
			want: []string{"got INT", "got TERM"},
		},
		{
			name: "kill after the grace", script: deaf, stop: time.Millisecond, first: syscall.SIGTERM,
			want: []string{"got INT", "got TERM"},
		},
		{
			name: "second signal kills", script: script, stop: time.Hour, first: syscall.SIGTERM,
			second: syscall.SIGTERM, want: []string{"got INT"}, absent: []string{"got TERM"},
		},
		{
			name: "second signal to a wrapper terminates", script: script, stop: time.Hour, relay: true,
			first: syscall.SIGTERM, second: os.Interrupt, want: []string{"got INT", "got TERM"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			signals := make(chan os.Signal)
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctx, stop := proc.NotifyContext(parent, signals, func() {})
			defer stop()
			_, terminal := testhelpers.OpenPTY(t)
			read, write, err := os.Pipe()
			require.NoError(t, err)
			defer read.Close()
			require.NoError(t, read.SetReadDeadline(time.Now().Add(30*time.Second)))
			cmd := proc.Command(ctx, "bash", "-c", tc.script)
			cmd.Stdin, cmd.Stdout = terminal, write
			cmd.StopTimeout, cmd.Relay = tc.stop, tc.relay
			done := make(chan error, 1)
			go func() {
				done <- cmd.Run()
				_ = write.Close()
			}()

			out := bufio.NewReader(read)
			got := readUntil(t, out, "ready")
			if tc.cancel {
				cancel()
			} else {
				signals <- tc.first
			}
			if tc.second != nil {
				// a child that got nothing from the first signal has nothing to say before the second
				if tc.first != os.Interrupt {
					got += readUntil(t, out, "got INT")
				}
				signals <- tc.second
			}
			rest, err := io.ReadAll(out)
			require.NoError(t, err)
			got += string(rest)
			require.Error(t, <-done)
			for _, want := range tc.want {
				assert.Contains(t, got, want)
			}
			for _, absent := range tc.absent {
				assert.NotContains(t, got, absent)
			}
		})
	}
}
