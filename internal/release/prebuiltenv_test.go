package release_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/release"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func commitAt(t *testing.T, dir, date string) {
	t.Helper()
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false",
			"commit", "-q", "--allow-empty", "-m", "c"},
	} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_COMMITTER_DATE="+date, "GIT_AUTHOR_DATE="+date)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
}

func TestPrebuiltEnv(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		existing string // "", "link" or "file" at the link path
		wantErr  string
	}{
		{name: "creates the link"},
		{name: "replaces a link", existing: "link"},
		{name: "keeps a regular file", existing: "file", wantErr: "is not a link"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			commitAt(t, dir, "@1700000000 +0000")
			bin := filepath.Join(dir, "toolkit")
			link := filepath.Join(dir, "toolkit-import-binary")
			switch tc.existing {
			case "link":
				require.NoError(t, os.Symlink("elsewhere", link))
			case "file":
				require.NoError(t, os.WriteFile(link, nil, 0o644))
			}
			env := filepath.Join(dir, "env")
			var stdout bytes.Buffer
			err := (&release.PrebuiltEnvCmd{Dir: dir, Toolkit: bin}).Run(&runtime.Runtime{
				Ctx: context.Background(), Stdout: &stdout, Stderr: &stdout,
				LookupEnv: func(k string) (string, bool) { return env, k == "GITHUB_ENV" },
			})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			target, err := os.Readlink(link)
			require.NoError(t, err)
			assert.Equal(t, bin, target)
			data, err := os.ReadFile(env)
			require.NoError(t, err)
			assert.Equal(t, "SOURCE_DATE_EPOCH=1700000000\n", string(data))
			assert.Equal(t, link+" -> "+bin+"\nSOURCE_DATE_EPOCH=1700000000\n", stdout.String())
		})
	}
}
