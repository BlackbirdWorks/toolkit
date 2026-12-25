package main_test

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

// TestSignals sends real signals to the built binary: the workload of `pgo check` and what it started
// must be gone afterwards.
func TestSignals(t *testing.T) {
	t.Parallel()

	tool := filepath.Join(t.TempDir(), "toolkit")
	out, err := exec.Command("go", "build", "-o", tool, ".").CombinedOutput()
	require.NoError(t, err, string(out))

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
			name: "step soft passes the cancellation on", wrap: []string{"step", "soft", "--"},
			onInt: "echo got INT; exit 0", signals: []os.Signal{syscall.SIGTERM}, want: "got INT",
		},
		{
			name: "second signal to step soft", wrap: []string{"step", "soft", "--"}, onInt: "echo got INT",
			signals: []os.Signal{syscall.SIGINT, syscall.SIGTERM}, want: "got INT",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			rustc := testhelpers.WriteExec(t, filepath.Join(dir, "rustc"), "#!/bin/sh\necho 'host: h'\n")
			script := testhelpers.WriteExec(
				t,
				filepath.Join(dir, "work.sh"),
				"trap '' INT TERM; sleep 600 &\ntrap '"+tc.onInt+"' INT; trap - TERM\necho ready\nwhile :; do :; done\n",
			)
			workload := filepath.Join(dir, "w.yaml")
			require.NoError(t, os.WriteFile(workload, []byte("run: [bash, \""+script+"\"]\n"), 0o644))
			check := []string{"pgo", "check", "--binary", rustc, "--workload", workload, "--dir", dir, "--rustc", rustc}
			argv := check
			if tc.wrap != nil {
				argv = append(append(append([]string{}, tc.wrap...), tool), check...)
			}
			// every process holds the write end: the end of the file means they are all gone
			read, write, err := os.Pipe()
			require.NoError(t, err)
			defer read.Close()
			cmd := exec.Command(tool, argv...)
			cmd.Stdout, cmd.Stderr = write, write
			cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
			require.NoError(t, cmd.Start())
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
