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
		toolkit  string // --toolkit, "toolkit" (the binary), "toolkit-import-binary" or "alias" to that
		readOnly bool   // the directory of the link
		wantErr  string
	}{
		{name: "creates the link", toolkit: "toolkit"},
		{name: "replaces a link", toolkit: "toolkit", existing: "link"},
		{name: "keeps a regular file", toolkit: "toolkit", existing: "file", wantErr: "is not a link"},
		{name: "toolkit is the link itself", toolkit: "toolkit-import-binary", existing: "link"},
		{name: "toolkit is an alias of the link", toolkit: "alias", existing: "link"},
		{
			name: "the old link cannot be removed", toolkit: "toolkit", existing: "link", readOnly: true,
			wantErr: "permission denied",
		},
		{name: "toolkit does not exist", toolkit: "missing", existing: "link", wantErr: "resolve the toolkit binary"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			commitAt(t, dir, "@1700000000 +0000")
			bin := filepath.Join(dir, "toolkit")
			link := filepath.Join(dir, "toolkit-import-binary")
			require.NoError(t, os.WriteFile(bin, nil, 0o755))
			require.NoError(t, os.Symlink(link, filepath.Join(dir, "alias")))
			switch tc.existing {
			case "link":
				require.NoError(t, os.Symlink(bin, link))
			case "file":
				require.NoError(t, os.WriteFile(link, nil, 0o644))
			}
			if tc.readOnly {
				require.NoError(t, os.Chmod(dir, 0o555))
				t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
			}
			env := filepath.Join(dir, "env")
			var stdout bytes.Buffer
			err = (&release.PrebuiltEnvCmd{Dir: dir, Toolkit: filepath.Join(dir, tc.toolkit)}).Run(&runtime.Runtime{
				Ctx: context.Background(), Stdout: &stdout, Stderr: &stdout,
				LookupEnv: func(k string) (string, bool) { return env, k == "GITHUB_ENV" },
			})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				if tc.existing == "link" {
					kept, readErr := os.Readlink(link)
					require.NoError(t, readErr)
					assert.Equal(t, bin, kept)
				}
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
