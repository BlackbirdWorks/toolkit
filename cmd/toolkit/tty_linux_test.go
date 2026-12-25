package main_test

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

// TestTerminal runs the built binary on a pseudo terminal: the command reads it, and what is typed there
// reaches the command once.
func TestTerminal(t *testing.T) {
	t.Parallel()

	const (
		ctrlC = "\x03"
		soft  = "soft"
		again = "retry"
		// the command goes on after an interrupt until it reads a line. It fails then: it can end before toolkit
		// has seen the keyboard's signal, so a success would not tell whether toolkit was interrupted
		counting = `trap 'echo got INT' INT; echo ready; until read -r x; do :; done; echo "got:$x"; exit 3`
		deaf     = `trap 'echo got INT' INT; trap '' TERM; echo ready; while :; do read -r x; done`
	)
	wraps := map[string][]string{
		soft:  {"step", "soft", "--stop-timeout", "1h", "--"},
		again: {"retry", "--attempts", "1", "--"},
	}
	type step struct {
		typed  string
		signal os.Signal
		want   string
	}
	tests := []struct {
		name    string
		script  string
		steps   []step
		wantErr bool
	}{
		{
			name: "reads a line", script: `echo ready; read -r x; echo "got:$x"`,
			steps: []step{{typed: "hello\n", want: "got:hello"}},
		},
		{
			name: "interrupt from the keyboard", script: counting, wantErr: true,
			steps: []step{{typed: ctrlC, want: "got INT"}, {typed: "hello\n", want: "got:hello"}},
		},
		{
			name: "terminate from elsewhere is passed on as an interrupt", script: counting, wantErr: true,
			steps: []step{{signal: syscall.SIGTERM, want: "got INT"}, {typed: "hello\n", want: "got:hello"}},
		},
		{
			// the first signal comes from elsewhere: the command's answer shows that toolkit has taken it, so
			// the one from the keyboard cannot merge with it
			name: "interrupt from the keyboard as the second signal ends it", script: deaf, wantErr: true,
			steps: []step{{signal: syscall.SIGTERM, want: "got INT"}, {typed: ctrlC}},
		},
	}
	tool := buildTool(t)
	for _, tc := range tests {
		for wrap, args := range wraps {
			t.Run(wrap+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				group := filepath.Join(t.TempDir(), "group")
				killGroupOf(t, group)
				master, slave := testhelpers.OpenPTY(t)
				require.NoError(t, master.SetDeadline(time.Now().Add(readLimit)))
				argv := append(append([]string{}, args...), "bash", "-c", `echo $$ > "$0"; `+tc.script, group)
				cmd := exec.Command(tool, argv...)
				cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
				cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
				// a session of its own with the pseudo terminal as its controlling terminal
				cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
				require.NoError(t, cmd.Start())
				t.Cleanup(func() { _ = cmd.Process.Kill() })
				require.NoError(t, slave.Close())

				screen := bufio.NewReader(master)
				got := readScreen(t, screen, "ready")
				for _, s := range tc.steps {
					if s.signal != nil {
						require.NoError(t, cmd.Process.Signal(s.signal))
					} else {
						_, err := master.WriteString(s.typed)
						require.NoError(t, err)
					}
					if s.want != "" {
						got += readScreen(t, screen, s.want)
					}
				}
				// the terminal reports an error once nothing holds it: every process is gone
				for {
					line, err := screen.ReadString('\n')
					got += line
					if err != nil {
						require.NotErrorIs(t, err, os.ErrDeadlineExceeded, "screen: %s", got)
						break
					}
				}
				err := cmd.Wait()
				if tc.wantErr {
					require.Error(t, err, "screen: %s", got)
				} else {
					require.NoError(t, err)
				}
				if tc.script == counting {
					assert.Equal(t, 1, strings.Count(got, "got INT"), "screen: %s", got)
				}
			})
		}
	}
}

// readScreen reads lines until one ends with want: a terminal echoes what is typed on the same line.
func readScreen(t *testing.T, r *bufio.Reader, want string) string {
	t.Helper()
	var all string
	for {
		line, err := r.ReadString('\n')
		all += line
		require.NoError(t, err, "screen so far: %s", all)
		if strings.HasSuffix(strings.TrimRight(line, "\r\n"), want) {
			return all
		}
	}
}
