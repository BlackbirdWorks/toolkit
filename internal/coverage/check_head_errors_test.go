package coverage_test

import (
	"context"
	"io"
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/coverage"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func TestCheckHeadWithoutCommits(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		commit  bool
		wantErr string
	}{
		{name: "no commit", wantErr: "resolve HEAD tree"},
		{name: "not a merge commit", commit: true, wantErr: "resolve PR head tree"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			git := func(args ...string) {
				cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
				cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
				out, err := cmd.CombinedOutput()
				require.NoError(t, err, string(out))
			}
			git("init", "-q")
			if tc.commit {
				git(
					"-c",
					"user.name=t",
					"-c",
					"user.email=t@example.invalid",
					"commit",
					"-q",
					"--allow-empty",
					"-m",
					"c",
				)
			}
			err := (&coverage.CheckHeadCmd{Event: "pull_request", Dir: dir}).Run(
				&runtime.Runtime{Ctx: context.Background(), Stdout: io.Discard, Stderr: io.Discard})
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}
