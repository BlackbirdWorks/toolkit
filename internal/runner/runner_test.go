package runner_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/runner"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func makeRT(outPath string) (*runtime.Runtime, *bytes.Buffer) {
	var stdout bytes.Buffer
	rt := &runtime.Runtime{
		Ctx:    context.Background(),
		Stdin:  &bytes.Buffer{},
		Stdout: &stdout,
		Stderr: &bytes.Buffer{},
		LookupEnv: func(k string) (string, bool) {
			if k == "GITHUB_OUTPUT" {
				return outPath, outPath != ""
			}
			return "", false
		},
	}
	return rt, &stdout
}

func TestSwapCmd(t *testing.T) {
	t.Parallel()

	t.Run("skips when active swap already exists", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		swaps := filepath.Join(dir, "swaps")
		require.NoError(t, os.WriteFile(swaps, []byte("Filename Type Size Used Priority\n/swapfile file 1024 0 -2\n"), 0o600))
		rt, stdout := makeRT("")
		err := (&runner.SwapCmd{ProcSwaps: swaps, Size: "4G", Path: filepath.Join(dir, "s")}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "skipping")
	})

	t.Run("runs fallocate chmod mkswap swapon via sudo-bin", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		logFile := filepath.Join(dir, "calls.log")
		fakeSudo := filepath.Join(dir, "sudo")
		require.NoError(t, os.WriteFile(fakeSudo, []byte("#!/usr/bin/env bash\necho \"$*\" >> "+logFile+"\nexit 0\n"), 0o755))
		swaps := filepath.Join(dir, "swaps")
		require.NoError(t, os.WriteFile(swaps, []byte("Filename Type Size Used Priority\n"), 0o600))

		rt, stdout := makeRT("")
		err := (&runner.SwapCmd{
			Size:      "2G",
			Path:      filepath.Join(dir, "swap"),
			Replace:   true,
			Sudo:      true,
			ProcSwaps: swaps,
			SudoBin:   fakeSudo,
		}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "enabled 2G swap")
		calls, _ := os.ReadFile(logFile)
		text := string(calls)
		assert.Contains(t, text, "swapoff -a")
		assert.Contains(t, text, "fallocate -l 2G")
		assert.Contains(t, text, "chmod 0600")
		assert.Contains(t, text, "mkswap")
		assert.Contains(t, text, "swapon")
	})
}

func TestFreeDiskCmd(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	require.NoError(t, os.MkdirAll(victim, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(victim, "file"), []byte("data"), 0o600))

	outPath := filepath.Join(dir, "gh.out")
	rt, stdout := makeRT(outPath)
	err := (&runner.FreeDiskCmd{
		Paths:  []string{victim},
		Mount:  dir,
		DryRun: true,
	}).Run(rt)
	require.NoError(t, err)
	assert.Contains(t, stdout.String(), "would remove "+victim)
	_, sErr := os.Stat(victim)
	assert.NoError(t, sErr)

	rt2, stdout2 := makeRT(outPath)
	err = (&runner.FreeDiskCmd{
		Paths: []string{victim},
		Mount: dir,
	}).Run(rt2)
	require.NoError(t, err)
	assert.Contains(t, stdout2.String(), "disk cleanup:")
	_, sErr = os.Stat(victim)
	assert.ErrorIs(t, sErr, os.ErrNotExist)
}
