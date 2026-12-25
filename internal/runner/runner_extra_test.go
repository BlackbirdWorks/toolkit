package runner_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/runner"
	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

func TestSwapCmd_ExtraPaths(t *testing.T) {

	cases := []struct {
		name    string
		failCmd string
		wantErr string
	}{
		{name: "fallocate fails", failCmd: "fallocate", wantErr: "fallocate"},
		{name: "chmod fails", failCmd: "chmod", wantErr: "chmod"},
		{name: "mkswap fails", failCmd: "mkswap", wantErr: "mkswap"},
		{name: "swapon fails", failCmd: "swapon", wantErr: "swapon"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			fakeSudo := filepath.Join(dir, "sudo")
			script := "#!/usr/bin/env bash\nif [[ \"$2\" == \"" + tc.failCmd + "\" ]]; then exit 1; fi\nexit 0\n"
			testhelpers.WriteExec(t, fakeSudo, script)
			swaps := filepath.Join(dir, "swaps")
			require.NoError(t, os.WriteFile(swaps, []byte("header\n"), 0o600))
			rt, _ := makeRT("")
			err := (&runner.SwapCmd{
				Size:      "1G",
				Path:      filepath.Join(dir, "swap"),
				Sudo:      true,
				ProcSwaps: swaps,
				SudoBin:   fakeSudo,
			}).Run(rt)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}

	t.Run("missing proc-swaps proceeds and uses empty SudoBin default failure safely", func(t *testing.T) {
		dir := t.TempDir()
		rt, _ := makeRT("")
		err := (&runner.SwapCmd{
			Size:      "1G",
			Path:      filepath.Join(dir, "swap"),
			Sudo:      false,
			ProcSwaps: filepath.Join(dir, "no-such-swaps"),
		}).Run(rt)
		require.Error(t, err)
	})
}

func TestFreeDiskCmd_AllFlags(t *testing.T) {

	t.Run("dry-run prints all selected targets", func(t *testing.T) {
		dir := t.TempDir()
		rt, stdout := makeRT(filepath.Join(dir, "gh.out"))
		err := (&runner.FreeDiskCmd{
			Android:       true,
			Dotnet:        true,
			Haskell:       true,
			ToolCache:     true,
			LargePackages: true,
			DockerImages:  true,
			SwapStorage:   true,
			Paths:         []string{"/tmp/example-dir"},
			Mount:         dir,
			DryRun:        true,
		}).Run(rt)
		require.NoError(t, err)
		out := stdout.String()
		for _, want := range []string{
			"/usr/local/lib/android",
			"/usr/share/dotnet",
			"/opt/ghc",
			"/opt/hostedtoolcache",
			"/usr/local/share/boost",
			"docker image prune -af",
			"swapoff -a",
			"/tmp/example-dir",
		} {
			assert.Contains(t, out, want)
		}
	})

	t.Run("sudo docker and swap-storage run configured fake binaries", func(t *testing.T) {
		dir := t.TempDir()
		logFile := filepath.Join(dir, "calls.log")
		fakeBin := filepath.Join(dir, "fake")
		testhelpers.WriteExec(t, fakeBin, "#!/usr/bin/env bash\necho \"$*\" >> "+logFile+"\nexit 0\n")

		rt, stdout := makeRT("")
		err := (&runner.FreeDiskCmd{
			Paths:        []string{filepath.Join(dir, "x")},
			DockerImages: true,
			SwapStorage:  true,
			Sudo:         true,
			Mount:        dir,
			SudoBin:      fakeBin,
			DockerBin:    fakeBin,
		}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "removed ")
		calls, _ := os.ReadFile(logFile)
		text := string(calls)
		assert.Contains(t, text, "rm -rf")
		assert.Contains(t, text, "image prune -af")
		assert.Contains(t, text, "swapoff -a")
		assert.Contains(t, text, "rm -f /mnt/swapfile")
	})

	t.Run("non-sudo swap-storage handles absent swapfile", func(t *testing.T) {
		dir := t.TempDir()
		rt, _ := makeRT("")
		err := (&runner.FreeDiskCmd{SwapStorage: true, Mount: dir}).Run(rt)
		require.NoError(t, err)
	})
}
