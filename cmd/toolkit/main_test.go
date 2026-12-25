//go:build unix

package main_test

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

// readLimit bounds every read: a test that would wait for ever fails instead.
const readLimit = 30 * time.Second

func buildTool(t *testing.T) string {
	t.Helper()
	tool := filepath.Join(t.TempDir(), "toolkit")
	out, err := exec.Command("go", "build", "-o", tool, ".").CombinedOutput()
	require.NoError(t, err, string(out))
	return tool
}

// killGroupOf stops what a failed test left behind: the group whose id the script wrote to file.
func killGroupOf(t *testing.T, file string) {
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			return
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 1 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})
}

// TestSignals sends real signals to the built binary: the workload of `pgo check` and what it started
// must be gone afterwards. --stop-timeout is an hour, so only the signals themselves can end a wait.
func TestSignals(t *testing.T) {
	t.Parallel()

	tool := buildTool(t)
	tests := []struct {
		name    string
		wrap    []string
		onInt   string
		signals []os.Signal
		want    string
	}{
		{
			name: "second signal kills the workload", onInt: "echo got INT",
			signals: []os.Signal{syscall.SIGINT, syscall.SIGTERM}, want: "got INT",
		},
		{
			name: "step soft passes the cancellation on", wrap: []string{"step", "soft", "--stop-timeout", "1h", "--"},
			onInt: "echo got INT; exit 0", signals: []os.Signal{syscall.SIGTERM}, want: "got INT",
		},
		{
			name: "second signal to step soft", wrap: []string{"step", "soft", "--stop-timeout", "1h", "--"},
			onInt: "echo got INT", signals: []os.Signal{syscall.SIGINT, syscall.SIGTERM}, want: "got INT",
		},
		{
			name: "hangup", onInt: "echo got INT; exit 0", signals: []os.Signal{syscall.SIGHUP}, want: "got INT",
		},
		{
			name: "quit", onInt: "echo got INT; exit 0", signals: []os.Signal{syscall.SIGQUIT}, want: "got INT",
		},
		{
			name: "hangup of step soft", wrap: []string{"step", "soft", "--stop-timeout", "1h", "--"},
			onInt: "echo got INT; exit 0", signals: []os.Signal{syscall.SIGHUP}, want: "got INT",
		},
		{
			name: "quit of retry", wrap: []string{"retry", "--attempts", "1", "--"},
			onInt: "echo got INT; exit 0", signals: []os.Signal{syscall.SIGQUIT}, want: "got INT",
		},
		{
			name: "quit twice", onInt: "echo got INT",
			signals: []os.Signal{syscall.SIGQUIT, syscall.SIGHUP}, want: "got INT",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			group := filepath.Join(dir, "group")
			killGroupOf(t, group)
			rustc := testhelpers.WriteExec(t, filepath.Join(dir, "rustc"), "#!/bin/sh\necho 'host: h'\n")
			script := testhelpers.WriteExec(
				t,
				filepath.Join(dir, "work.sh"),
				"echo $$ > '"+group+"'\ntrap '' INT TERM; sleep 600 &\ntrap '"+tc.onInt+
					"' INT; trap - TERM\necho ready\nwhile :; do :; done\n",
			)
			workload := filepath.Join(dir, "w.yaml")
			require.NoError(t, os.WriteFile(workload, []byte("run: [bash, \""+script+"\"]\n"), 0o644))
			check := []string{
				"pgo", "check", "--binary", rustc, "--workload", workload, "--dir", dir, "--rustc", rustc,
				"--stop-timeout", "1h",
			}
			argv := check
			if tc.wrap != nil {
				argv = append(append(append([]string{}, tc.wrap...), tool), check...)
			}
			// every process holds the write end: the end of the file means they are all gone
			read, write, err := os.Pipe()
			require.NoError(t, err)
			defer read.Close()
			require.NoError(t, read.SetReadDeadline(time.Now().Add(readLimit)))
			cmd := exec.Command(tool, argv...)
			cmd.Stdout, cmd.Stderr = write, write
			cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
			require.NoError(t, cmd.Start())
			t.Cleanup(func() { _ = cmd.Process.Kill() })
			require.NoError(t, write.Close())

			lines := bufio.NewReader(read)
			got := readUntil(t, lines, "ready")
			require.NoError(t, cmd.Process.Signal(tc.signals[0]))
			got += readUntil(t, lines, tc.want)
			for _, sig := range tc.signals[1:] {
				require.NoError(t, cmd.Process.Signal(sig))
			}
			rest, err := io.ReadAll(lines)
			require.NoError(t, err)
			require.Error(t, cmd.Wait())
			assert.Contains(t, got+string(rest), tc.want)
		})
	}
}

// TestIgnoredHangup starts toolkit as nohup does: a hangup must not cancel anything.
func TestIgnoredHangup(t *testing.T) {
	t.Parallel()

	tool := buildTool(t)
	tests := []struct {
		name string
		wrap []string
	}{
		{name: "step soft", wrap: []string{"step", "soft", "--"}},
		{name: "retry", wrap: []string{"retry", "--attempts", "1", "--"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gate := filepath.Join(t.TempDir(), "gate")
			require.NoError(t, syscall.Mkfifo(gate, 0o600))
			argv := append([]string{"-c", `trap '' HUP; exec "$@"`, "bash", tool}, tc.wrap...)
			argv = append(argv, "bash", "-c", `echo ready; read -r x < "$0"; echo done`, gate)
			read, write, err := os.Pipe()
			require.NoError(t, err)
			defer read.Close()
			require.NoError(t, read.SetReadDeadline(time.Now().Add(readLimit)))
			cmd := exec.Command("bash", argv...)
			cmd.Stdout, cmd.Stderr = write, write
			cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
			require.NoError(t, cmd.Start())
			t.Cleanup(func() { _ = cmd.Process.Kill() })
			require.NoError(t, write.Close())
			// read and write, so that opening it does not wait for the reader
			open, err := os.OpenFile(gate, os.O_RDWR, 0)
			require.NoError(t, err)
			defer open.Close()

			lines := bufio.NewReader(read)
			readUntil(t, lines, "ready")
			require.NoError(t, cmd.Process.Signal(syscall.SIGHUP))
			_, err = open.WriteString("go\n")
			require.NoError(t, err)
			readUntil(t, lines, "done")
			require.NoError(t, cmd.Wait())
		})
	}
}

func TestPipedStdin(t *testing.T) {
	t.Parallel()

	tool := buildTool(t)
	tests := []struct {
		name string
		wrap []string
	}{
		{name: "step soft", wrap: []string{"step", "soft", "--"}},
		{name: "retry", wrap: []string{"retry", "--attempts", "1", "--"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(tool, append(tc.wrap, "bash", "-c", `read -r x; echo "got:$x"`)...)
			cmd.Stdin = strings.NewReader("hello\n")
			cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
			out, err := cmd.Output()
			require.NoError(t, err)
			assert.Equal(t, "got:hello\n", string(out))
		})
	}
}

func TestHelp(t *testing.T) {
	t.Parallel()

	tool := buildTool(t)
	tests := []struct {
		name string
		argv []string
	}{
		{name: "step soft", argv: []string{"step", "soft", "--help"}},
		{name: "retry", argv: []string{"retry", "--help"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, err := exec.Command(tool, tc.argv...).CombinedOutput()
			require.NoError(t, err, string(out))
			text := strings.Join(strings.Fields(string(out)), " ")
			assert.Contains(t, text, "SIGKILL")
			assert.Contains(t, text, "ignore the interrupt")
			assert.Contains(t, text, "terminal")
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
