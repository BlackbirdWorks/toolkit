package gha_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/gha"
)

func TestPathFileAndWritePath(t *testing.T) {
	t.Parallel()

	t.Run("lookup returns GITHUB_PATH or empty", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, "/tmp/p", gha.PathFile(func(k string) (string, bool) {
			if k == "GITHUB_PATH" {
				return "/tmp/p", true
			}
			return "", false
		}))
		assert.Empty(t, gha.PathFile(func(string) (string, bool) { return "", false }))
	})

	t.Run("empty path or dir is no-op", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, gha.WritePath("", "/usr/local/bin"))
		require.NoError(t, gha.WritePath("/nonexistent/path/file", ""))
	})

	t.Run("appends dir to path file and errors when unwritable", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		pf := filepath.Join(dir, "gh.path")
		require.NoError(t, gha.WritePath(pf, "/opt/bin"))
		require.NoError(t, gha.WritePath(pf, "/usr/local/bin"))
		got, err := os.ReadFile(pf)
		require.NoError(t, err)
		assert.Equal(t, "/opt/bin\n/usr/local/bin\n", string(got))

		require.ErrorContains(t, gha.WritePath(dir, "/opt/bin"), "open path file")
	})
}
