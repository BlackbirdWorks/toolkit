//go:build windows

package proc_test

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"

	"github.com/blackbirdworks/toolkit/internal/proc"
)

const helperEnv = "TOOLKIT_PROC_HELPER"

// The test binary is its own child: "parent" starts a "sleeper", prints the sleeper's pid and waits.
func init() {
	switch os.Getenv(helperEnv) {
	case "":
		return
	case "sleeper":
		block()
	case "parent":
		self, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		sleeper := exec.Command(self)
		sleeper.Env = append(os.Environ(), helperEnv+"=sleeper")
		if err := sleeper.Start(); err != nil {
			os.Exit(2)
		}
		os.Stdout.WriteString(strconv.Itoa(sleeper.Process.Pid) + "\n")
		block()
	}
	os.Exit(0)
}

func block() {
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt)
	<-c
}

func TestStopEndsTheWholeTree(t *testing.T) {
	t.Parallel()

	self, err := os.Executable()
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	read, write, err := os.Pipe()
	require.NoError(t, err)
	defer read.Close()

	cmd := proc.Command(ctx, self)
	cmd.Env = append(os.Environ(), helperEnv+"=parent")
	cmd.Stdout = write
	done := make(chan error, 1)
	go func() {
		done <- cmd.Run()
		_ = write.Close()
	}()

	line, err := bufio.NewReader(read).ReadString('\n')
	require.NoError(t, err)
	pid, err := strconv.ParseUint(strings.TrimSpace(line), 10, 32)
	require.NoError(t, err)
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	require.NoError(t, err)
	defer windows.CloseHandle(h)
	cancel()
	require.Error(t, <-done)

	// the grandchild must be gone, not only the direct child
	ev, err := windows.WaitForSingleObject(h, 30_000)
	require.NoError(t, err)
	assert.Equal(t, uint32(windows.WAIT_OBJECT_0), ev)
}
