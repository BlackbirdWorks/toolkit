package testhelpers_test

import (
	"bufio"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

// A program written by WriteExec runs on the terminal of OpenPTY and reads what is typed there.
func TestOpenPTY(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		typed string
		want  string
	}{
		{name: "a line", typed: "hello\n", want: "got:hello"},
		{name: "an empty line", typed: "\n", want: "got:"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			script := testhelpers.WriteExec(
				t, filepath.Join(t.TempDir(), "echo.sh"), "#!/bin/sh\nread -r x\necho \"got:$x\"\n")
			master, slave := testhelpers.OpenPTY(t)
			require.NoError(t, master.SetDeadline(time.Now().Add(30*time.Second)))
			cmd := exec.Command(script)
			cmd.Stdin, cmd.Stdout = slave, slave
			require.NoError(t, cmd.Start())
			t.Cleanup(func() { _ = cmd.Process.Kill() })
			_, err := master.WriteString(tc.typed)
			require.NoError(t, err)

			screen := bufio.NewReader(master)
			// the first line is the echo of what was typed
			_, err = screen.ReadString('\n')
			require.NoError(t, err)
			got, err := screen.ReadString('\n')
			require.NoError(t, err)
			assert.Equal(t, tc.want+"\r\n", got)
			require.NoError(t, cmd.Wait())
		})
	}
}
